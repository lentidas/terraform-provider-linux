package linux

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"al.essio.dev/pkg/shellescape"
	"github.com/hashicorp/terraform/communicator/remote"
)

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
	defer func() { _ = sc.l.remove(ctx, path, "") }()

	// Sensitive values travel in a private file instead of the command line, where the process list would show them.
	var envPath string
	if len(sc.sensitiveEnv) > 0 {
		envPath = path + ".env"
		defer func() { _ = sc.l.remove(ctx, envPath, "") }()
		if err = sc.l.upload(ctx, envPath, strings.NewReader(sc.sensitiveEnv.exports())); err != nil {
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
		err = fmt.Errorf("stderr: %s\nerror: %w", stderr, err)
		return
	}
	return stdout.String(), nil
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
		source = fmt.Sprintf(". %s && %s && ",
			shellescape.Quote(envPath), shellescape.QuoteCommand([]string{"rm", "-f", envPath}))
	}
	return fmt.Sprintf(`{ %s && %s && %s%s %s ;}`,
		shellescape.QuoteCommand([]string{"mkdir", "-p", sc.workdir}),
		shellescape.QuoteCommand([]string{"cd", sc.workdir}),
		source, inline.inline(), shellescape.QuoteCommand(append(sc.interpreter, scriptPath)),
	)
}
