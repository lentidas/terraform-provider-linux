package linux

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform/communicator/remote"
)

const scriptStartedMarker = "__LENTIDAS_LINUX_SCRIPT_STARTED__"

// scriptCleanupRun is the time one cleanup command gets once it has its turn on the host. The wait for that turn is
// bounded by the provider timeout instead, since other resources on the host can keep it busy for minutes.
var scriptCleanupRun = 10 * time.Second

type env map[string]string

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (e env) validate() error {
	for k := range e {
		if !envNamePattern.MatchString(k) {
			return fmt.Errorf("invalid environment variable name %q", k)
		}
	}
	return nil
}

// without returns a copy of e without the names that o defines.
func (e env) without(o env) env {
	m := make(env, len(e))
	for k, v := range e {
		if _, ok := o[k]; !ok {
			m[k] = v
		}
	}
	return m
}

func (e env) serialize(sep string) string {
	keys := make([]string, 0, len(e))
	for k := range e {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	b := strings.Builder{}
	for i, k := range keys {
		if i > 0 {
			b.WriteString(sep)
		}
		b.WriteString(k)
		b.WriteString("=")
		b.WriteString(shellescape.Quote(e[k]))
	}
	return b.String()
}

func (e env) inline() string {
	return e.serialize(" ")
}

func (e env) multiline() string {
	return e.serialize("\n")
}

// exports renders e as a file for a POSIX shell to source.
func (e env) exports() string {
	return "export " + e.serialize("\nexport ") + "\n"
}

type script struct {
	l *linux

	workdir string
	env     env
	// sensitiveEnv wins over env on a duplicate name, and its values never reach logs or error messages.
	sensitiveEnv env
	interpreter  []string
	body         string

	stdin io.Reader
}

type scriptExitError struct {
	err     error
	message string
}

func (e *scriptExitError) Error() string { return e.message }
func (e *scriptExitError) Unwrap() error { return e.err }

// scriptCleanupError reports the temporary files that could not be removed from the host. When it is the whole error
// of exec, the script itself succeeded.
type scriptCleanupError struct{ errs []error }

func (e *scriptCleanupError) Error() string { return errors.Join(e.errs...).Error() }

func (e *scriptCleanupError) Unwrap() []error { return e.errs }

// splitCleanupError separates the failure to clean up after a successful script, which must not undo the script's
// outcome, from the failures that do.
func splitCleanupError(err error) (cleanup, failure error) {
	if cleanupErr, ok := err.(*scriptCleanupError); ok {
		return cleanupErr, nil
	}
	return nil, err
}

func redact(s string, secrets map[string]string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}
	return s
}

func (sc *script) scriptForUpload() (io.Reader, error) {
	if len(sc.interpreter) == 0 {
		return strings.NewReader(sc.body), nil
	}

	// prevent communicator from appending #!/bin/sh
	reader := bufio.NewReader(strings.NewReader(sc.body))
	prefix, err := reader.Peek(2)
	if err != nil && err != io.EOF { // a body shorter than two bytes, such as `:`, has no shebang
		return nil, fmt.Errorf("Error reading script: %s", err)
	}
	var script bytes.Buffer
	if string(prefix) != "#!" {
		script.WriteString("#!\n")
	}
	_, _ = script.ReadFrom(reader)
	return &script, nil
}

func (sc *script) upload(ctx context.Context) (path string, err error) {
	path = sc.l.scriptPath(ctx)
	s, err := sc.scriptForUpload()
	if err != nil {
		return "", err
	}
	if err := sc.l.uploadScript(ctx, path, s); err != nil {
		return "", err
	}
	return
}

func (sc *script) exec(ctx context.Context) (res string, err error) {
	if err = sc.env.validate(); err != nil {
		return
	}
	if err = sc.sensitiveEnv.validate(); err != nil {
		return
	}

	path, err := sc.upload(ctx)
	if err != nil {
		return
	}
	envDir := ""
	defer func() {
		if cleanup := sc.cleanup(ctx, envDir, path); cleanup != nil {
			if err == nil {
				err = cleanup
			} else {
				err = errors.Join(err, cleanup)
			}
		}
	}()

	// Sensitive values travel in a private file instead of the command line, where the process list would show them.
	var envPath string
	if len(sc.sensitiveEnv) > 0 {
		id, idErr := uuid.NewRandom()
		if idErr != nil {
			err = fmt.Errorf("create sensitive environment staging path: %w", idErr)
			return
		}
		candidateDir := path + ".env-" + id.String()
		mkdir := shellescape.QuoteCommand([]string{"mkdir", "-m", "700", "--", candidateDir})
		if err = sc.l.exec(ctx, &remote.Cmd{Command: mkdir}); err != nil {
			err = fmt.Errorf("create sensitive environment staging directory: %w", err)
			return
		}
		envDir = candidateDir
		envPath = envDir + "/environment"
		if err = sc.l.upload(ctx, envPath, strings.NewReader(sc.sensitiveEnv.exports())); err != nil {
			err = fmt.Errorf("upload sensitive environment file: %w", err)
			return
		}
	}

	stdout, stderr := new(bytes.Buffer), new(bytes.Buffer)
	err = sc.l.exec(ctx, &remote.Cmd{
		Command: sc.command(path, envPath),
		Stdin:   sc.stdin,
		Stdout:  stdout,
		Stderr:  stderr,
	})
	if err != nil {
		status, exited := exitStatus(err)
		stderrText := redact(strings.ReplaceAll(stderr.String(), scriptStartedMarker, ""), sc.sensitiveEnv)
		err = fmt.Errorf("stderr: %s\nerror: %w", stderrText, err)
		if exited && strings.Contains(stderr.String(), scriptStartedMarker) {
			err = &scriptExitError{
				err:     err,
				message: fmt.Sprintf("stderr: %s\nerror: script exited with status %d", stderrText, status),
			}
		}
		return
	}
	return stdout.String(), nil
}

// cleanup removes what exec left on the host. An operation that was cancelled still cleans up. It returns a
// *scriptCleanupError for what it could not remove, or nil.
func (sc *script) cleanup(ctx context.Context, envDir, path string) error {
	ctx = context.WithoutCancel(ctx)
	wait := sc.l.hostWait(ctx)

	var errs []error
	if envDir != "" {
		if err := sc.l.removeWithin(ctx, wait, scriptCleanupRun, envDir); err != nil {
			errs = append(errs, fmt.Errorf("remove sensitive environment staging directory: %w", err))
		}
	}
	if err := sc.l.removeWithin(ctx, wait, scriptCleanupRun, path); err != nil {
		errs = append(errs, fmt.Errorf("remove temporary script: %w", err))
	}
	if len(errs) == 0 {
		return nil
	}
	return &scriptCleanupError{errs: errs}
}

// command runs the script in its working directory. The env file, when given, is sourced and removed before the script
// starts, and its values win over the inline ones.
func (sc *script) command(scriptPath, envPath string) string {
	inline, source := sc.env, ""
	if envPath != "" {
		if !strings.Contains(envPath, "/") {
			envPath = "./" + envPath // `.` searches PATH for a name without a slash
		}
		inline = sc.env.without(sc.sensitiveEnv)
		source = fmt.Sprintf(". %s && /bin/rm -f -- %s && ",
			shellescape.Quote(envPath), shellescape.Quote(envPath))
	}
	checkInterpreter := func(executable string) string {
		if strings.Contains(executable, "/") {
			return fmt.Sprintf("[ -x %s ]", shellescape.Quote(executable))
		}
		check := fmt.Sprintf("command -v -- %s >/dev/null 2>&1", shellescape.Quote(executable))
		if inline.inline() != "" {
			return inline.inline() + " " + check
		}
		return check
	}

	command := []string{scriptPath}
	check := "/bin/sh"
	if len(sc.interpreter) > 0 {
		command = append(sc.interpreter, scriptPath)
		check = sc.interpreter[0]
	} else if strings.HasPrefix(sc.body, "#!") {
		shebang := strings.SplitN(sc.body, "\n", 2)[0]
		if fields := strings.Fields(strings.TrimPrefix(shebang, "#!")); len(fields) > 0 {
			check = fields[0]
		}
	}
	preflight := checkInterpreter(check)
	run := shellescape.QuoteCommand(command)
	if inlineEnv := inline.inline(); inlineEnv != "" {
		run = inlineEnv + " " + run
	}
	return fmt.Sprintf(`{ %s && %s && ( %s%s && printf '%%s\n' '%s' >&2 && %s ) ;}`,
		shellescape.QuoteCommand([]string{"mkdir", "-p", sc.workdir}),
		shellescape.QuoteCommand([]string{"cd", sc.workdir}),
		source, preflight, scriptStartedMarker, run,
	)
}
