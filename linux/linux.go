package linux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform/communicator/remote"
	"github.com/hashicorp/terraform/communicator/ssh"
	"github.com/hashicorp/terraform/terraform"
	"github.com/spf13/cast"
	cryptossh "golang.org/x/crypto/ssh"
)

var (
	errPathNotExist = errors.New("Path doesn't exist") // asuming read permission is allowed
	errNil          = errors.New("unexpected nil object")
)

type linux struct {
	connInfo map[string]string

	comm      *ssh.Communicator
	commMutex sync.Mutex
	// shared replaces commMutex for connections that reach the same host through the same provider_override id.
	shared *sync.Mutex

	// connectMu serializes connecting and guards comm and unreachable.
	connectMu   sync.Mutex
	unreachable error

	// Forwards live on their own connection, so cancelling a command, which closes its connection, leaves them up.
	fwdSetup  sync.Mutex // serializes opening forwards
	fwdMu     sync.Mutex // guards the fields below
	fwdComm   *ssh.Communicator
	forwards  map[forwardKey]*localForward
	fwdClosed bool
}

// communicator returns the connection, which is made by the first operation that needs it. A failed attempt is not
// remembered, since the next one may succeed, for example when the host was not ready yet or the operation that tried
// was cancelled. The exception is a host that did not answer within the timeout, which would otherwise cost the whole
// timeout again for every operation that follows.
func (l *linux) communicator(ctx context.Context) (*ssh.Communicator, error) {
	l.connectMu.Lock()
	defer l.connectMu.Unlock()

	if l.comm != nil {
		return l.comm, nil
	}
	if l.unreachable != nil {
		return nil, l.unreachable
	}
	comm, err := l.connect(ctx)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			l.unreachable = err
		}
		return nil, err
	}
	l.comm = comm
	return comm, nil
}

// checkHostKey refuses a connection that would not verify the host, unless that was asked for explicitly. It runs when
// connecting, not when configuring, since the settings of a resource can override those of the provider.
func checkHostKey(connInfo map[string]string) error {
	if cast.ToBool(connInfo[attrProviderSkipHostKeyVerification]) {
		for _, attr := range []string{attrProviderHostKey, attrProviderBastionHostKey} {
			if connInfo[attr] != "" {
				return fmt.Errorf("%s cannot be combined with %s: either verify the host or skip the verification",
					attrProviderSkipHostKeyVerification, attr)
			}
		}
		return nil
	}
	if connInfo[attrProviderHostKey] == "" {
		host := "the host"
		if connInfo[attrProviderHost] != "" {
			host = connInfo[attrProviderHost]
		}
		return fmt.Errorf("the host key of %s is not set, so the host cannot be verified: set %s to its public key, "+
			"for example the output of `ssh-keyscan -t ed25519 <host> | cut -d' ' -f2-`, or set %s to true to accept "+
			"any host key", host, attrProviderHostKey, attrProviderSkipHostKeyVerification)
	}
	return nil
}

func (l *linux) connect(ctx context.Context) (*ssh.Communicator, error) {
	if err := checkHostKey(l.connInfo); err != nil {
		return nil, err
	}
	comm, err := ssh.NewNoPty(&terraform.InstanceState{Ephemeral: terraform.EphemeralState{ConnInfo: l.connInfo}})
	if err != nil {
		return nil, err
	}
	if err := connectSSH(ctx, comm); err != nil {
		return nil, errors.Join(err, comm.Disconnect())
	}
	return comm, nil
}

// lock waits for the communicator until ctx ends, so an operation stuck on the host cannot hold up a bounded one.
func (l *linux) lock(ctx context.Context) (unlock func(), err error) {
	mu := l.shared
	if mu == nil {
		mu = &l.commMutex
	}
	locked := make(chan struct{})
	go func() {
		mu.Lock()
		close(locked)
	}()
	select {
	case <-locked:
		return mu.Unlock, nil
	case <-ctx.Done():
		go func() {
			<-locked
			mu.Unlock()
		}()
		return nil, ctx.Err()
	}
}

func connectSSH(ctx context.Context, comm *ssh.Communicator) error {
	ctx, cancel := context.WithTimeout(ctx, comm.Timeout())
	defer cancel()

	var lastErr error
	for delay := 500 * time.Millisecond; ; delay = min(2*delay, 10*time.Second) {
		if err := ctx.Err(); err != nil {
			if lastErr == nil {
				return fmt.Errorf("SSH connection setup: %w", err)
			}
			return fmt.Errorf("SSH connection setup: %w (last attempt: %v)", err, lastErr)
		}

		lastErr = comm.ConnectContext(ctx, nil)
		if lastErr == nil {
			return nil
		}
		var networkErr net.Error
		if ctx.Err() == nil && !errors.As(lastErr, &networkErr) {
			return lastErr
		}

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

// exitStatus reports the status of a command that ran to its end. The communicator also reports a broken connection or
// a session closed without a status as a remote.ExitError, but those say nothing about the command and its effects.
func exitStatus(err error) (status int, exited bool) {
	var exitErr *remote.ExitError
	if !errors.As(err, &exitErr) {
		return 0, false
	}
	var sshExit *cryptossh.ExitError
	if exitErr.Err != nil && !errors.As(exitErr.Err, &sshExit) {
		return 0, false
	}
	return exitErr.ExitStatus, true
}

func (l *linux) exec(ctx context.Context, cmd *remote.Cmd) (err error) {
	unlock, err := l.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return l.execLocked(ctx, cmd)
}

// execWithin waits at most wait for its turn on the host, then gives the command itself at most run. The commands of
// other resources can keep the host busy for minutes, which is not a reason to cut a short command off.
func (l *linux) execWithin(ctx context.Context, wait, run time.Duration, cmd *remote.Cmd) error {
	lockCtx, cancel := context.WithTimeout(ctx, wait)
	unlock, err := l.lock(lockCtx)
	cancel()
	if err != nil {
		return err
	}
	defer unlock()

	runCtx, cancel := context.WithTimeout(ctx, run)
	defer cancel()
	return l.execLocked(runCtx, cmd)
}

// hostWait is how long work that must not be skipped may wait for its turn on the host: as long as connecting may take.
func (l *linux) hostWait(ctx context.Context) time.Duration {
	if c, err := l.communicator(ctx); err == nil && c.Timeout() > 0 {
		return c.Timeout()
	}
	return ssh.DefaultTimeout
}

// execLocked runs cmd and needs the caller to hold the host.
func (l *linux) execLocked(ctx context.Context, cmd *remote.Cmd) (err error) {
	c, err := l.communicator(ctx)
	if err != nil {
		return
	}
	if err = c.StartContext(ctx, cmd); err != nil {
		return
	}
	return cmd.Wait()
}

func (l *linux) upload(ctx context.Context, path string, input io.Reader) (err error) {
	unlock, err := l.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	c, err := l.communicator(ctx)
	if err != nil {
		return
	}
	return c.UploadContext(ctx, path, input)
}

func (l *linux) uploadScript(ctx context.Context, path string, input io.Reader) (err error) {
	unlock, err := l.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	c, err := l.communicator(ctx)
	if err != nil {
		return
	}
	return c.UploadScriptContext(ctx, path, input)
}

func (l *linux) scriptPath(ctx context.Context) string {
	c, err := l.communicator(ctx)
	if err != nil {
		return ""
	}
	return c.ScriptPath()
}

type permission struct {
	owner uint32
	group uint32
	mode  string
}

// Linux reserves the maximum uint32 value as the "no change" ID (-1) of chown.
const maxLinuxID = 4294967294

var modePattern = regexp.MustCompile(`^[0-7]{3,4}$`)

func validateID(v interface{}, k string) (ws []string, errs []error) {
	if id, ok := v.(int); !ok || id < 0 || int64(id) > maxLinuxID {
		errs = append(errs, fmt.Errorf("%q must be between 0 and %d, got %v", k, int64(maxLinuxID), v))
	}
	return
}

func validateMode(v interface{}, k string) (ws []string, errs []error) {
	if s, ok := v.(string); !ok || !modePattern.MatchString(s) {
		errs = append(errs, fmt.Errorf("%q must be three or four octal digits, for example 644 or 0644", k))
	}
	return
}

// The remote reports modes without leading zeros, so 0644 and 644 must not be a difference.
func suppressEquivalentMode(k, old, new string, d *schema.ResourceData) bool {
	o, errOld := strconv.ParseUint(old, 8, 16)
	n, errNew := strconv.ParseUint(new, 8, 16)
	return errOld == nil && errNew == nil && o == n
}

func (l *linux) setPermission(ctx context.Context, path string, p permission) (err error) {
	pathSafe := shellescape.Quote(path)
	cmd := fmt.Sprintf(`{ chown %d:%d %s && chmod %s %s ;}`,
		p.owner, p.group, pathSafe, shellescape.Quote(p.mode), pathSafe)
	return l.exec(ctx, &remote.Cmd{Command: cmd})
}

func (l *linux) getPermission(ctx context.Context, path string) (p permission, err error) {
	stdout := new(bytes.Buffer)
	stderr := new(bytes.Buffer)
	// Only ENOENT means absence; other stat failures must not cause Terraform to forget a managed resource.
	cmd := "LC_ALL=C " + shellescape.QuoteCommand([]string{"stat", "-c", "%u %g %a", "--", path})
	err = l.exec(ctx, &remote.Cmd{Command: cmd, Stdout: stdout, Stderr: stderr})
	if status, exited := exitStatus(err); exited && status == 1 &&
		strings.HasSuffix(stderr.String(), ": No such file or directory\n") {
		err = errPathNotExist
		return
	}
	if err != nil {
		if stderr.Len() > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
		}
		return
	}

	out, err := stdout.ReadString('\n')
	if err != nil {
		return
	}
	parts := strings.Split(strings.TrimSpace(out), " ")
	if len(parts) != 3 {
		err = fmt.Errorf("malformed output of %q: %q", cmd, out)
		return
	}
	owner, err := strconv.ParseUint(parts[0], 10, 32)
	if err != nil {
		err = fmt.Errorf("while parsing owner id %q: %w", parts[0], err)
		return
	}
	group, err := strconv.ParseUint(parts[1], 10, 32)
	if err != nil {
		err = fmt.Errorf("while parsing group id %q: %w", parts[1], err)
		return
	}
	p = permission{
		owner: uint32(owner),
		group: uint32(group),
		mode:  strings.Repeat("0", max(0, 3-len(parts[2]))) + parts[2], // stat drops the leading zeros of "%a"
	}
	return
}

// pathFree is a shell test that succeeds when nothing exists at the path. -e follows symlinks, so a dangling one looks
// free to it, and the provider would then write through the link or leave the link behind. -L catches it.
func pathFree(quotedPath string) string {
	return fmt.Sprintf("{ [ ! -e %[1]s ] && [ ! -L %[1]s ] ;}", quotedPath)
}

func (l *linux) reservePath(ctx context.Context, path string) (err error) {
	cmd := pathFree(shellescape.Quote(path))
	if err = l.exec(ctx, &remote.Cmd{Command: cmd}); err != nil {
		if _, exited := exitStatus(err); !exited {
			return err
		}
		return fmt.Errorf("path '%s' exist", path)
	}
	return
}

func (l *linux) mkdirp(ctx context.Context, path string) (err error) {
	cmd := shellescape.QuoteCommand([]string{"mkdir", "-p", path})
	return l.exec(ctx, &remote.Cmd{Command: cmd})
}

func (l *linux) cat(ctx context.Context, path string) (s string, err error) {
	stdout := new(bytes.Buffer)
	cmd := shellescape.QuoteCommand([]string{"cat", path})
	if err = l.exec(ctx, &remote.Cmd{Command: cmd, Stdout: stdout}); err != nil {
		return
	}
	return stdout.String(), nil
}

func (l *linux) mv(ctx context.Context, old, new string) (err error) {
	cmd := shellescape.QuoteCommand([]string{"mv", old, new})
	return l.exec(ctx, &remote.Cmd{Command: cmd})
}

func (l *linux) remove(ctx context.Context, path, recyclePath string) (err error) {
	if path == "" {
		return
	}
	return l.exec(ctx, &remote.Cmd{Command: removeCommand(path, recyclePath)})
}

// removeWithin removes path for good, with the time limits of execWithin.
func (l *linux) removeWithin(ctx context.Context, wait, run time.Duration, path string) error {
	if path == "" {
		return nil
	}
	return l.execWithin(ctx, wait, run, &remote.Cmd{Command: removeCommand(path, "")})
}

func removeCommand(path, recyclePath string) string {
	var cmd string
	if recyclePath != "" {
		// The folder is created without -p, so an existing one is an error instead of a silent reuse, and the random
		// suffix keeps removals in the same second apart.
		recycleFolder := fmt.Sprintf("%s/%d-%s", recyclePath, time.Now().Unix(), uuid.NewString()[:8])
		cmd = fmt.Sprintf(`{ %s || { %s && %s && %s ;} ;}`,
			pathFree(shellescape.Quote(path)),
			shellescape.QuoteCommand([]string{"mkdir", "-p", recyclePath}),
			shellescape.QuoteCommand([]string{"mkdir", recycleFolder}),
			shellescape.QuoteCommand([]string{"mv", path, recycleFolder}),
		)
	} else {
		cmd = fmt.Sprintf(`{ %s || %s ;}`,
			pathFree(shellescape.Quote(path)),
			shellescape.QuoteCommand([]string{"rm", "-rf", path}),
		)
	}
	return cmd
}
