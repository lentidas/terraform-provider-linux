package linux

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/hashicorp/terraform/communicator/ssh"
	cryptossh "golang.org/x/crypto/ssh"
)

const (
	forwardMinBackoff = 5 * time.Millisecond
	forwardMaxBackoff = time.Second
)

var errForwardsClosed = errors.New("the connection was closed, so it cannot open local forwards")

// forwardKey identifies a forward by what the configuration asked for, so a port of 0 stands for the same forward on
// every read.
type forwardKey struct {
	localHost  string
	localPort  int
	remoteHost string
	remotePort int
}

func (k forwardKey) local() string { return net.JoinHostPort(k.localHost, strconv.Itoa(k.localPort)) }
func (k forwardKey) remote() string {
	return net.JoinHostPort(k.remoteHost, strconv.Itoa(k.remotePort))
}

// lforwardTCP returns the port of the forward for key and opens it if there is none. The forward belongs to the
// connection, not to ctx: the context of a read ends as soon as the read returns, long before whatever uses the forward
// is done. It lasts until closeForwards or until its SSH connection is lost; ctx only bounds the SSH setup.
func (l *linux) lforwardTCP(ctx context.Context, key forwardKey) (port int, err error) {
	l.fwdSetup.Lock()
	defer l.fwdSetup.Unlock()

	l.fwdMu.Lock()
	closed, existing, comm := l.fwdClosed, l.forwards[key], l.fwdComm
	l.fwdMu.Unlock()
	if closed {
		return 0, errForwardsClosed
	}
	if existing != nil {
		return existing.port(), nil
	}

	if comm == nil {
		if comm, err = l.connect(ctx); err != nil {
			return 0, err
		}
		l.fwdMu.Lock()
		if l.fwdClosed {
			l.fwdMu.Unlock()
			return 0, errors.Join(errForwardsClosed, comm.Disconnect())
		}
		l.fwdComm = comm
		l.fwdMu.Unlock()
	}

	listener, err := net.Listen("tcp", key.local())
	if err != nil {
		return 0, err
	}
	f := newLocalForward(key, listener, comm, l.forwardDied)

	l.fwdMu.Lock()
	if l.fwdClosed {
		l.fwdMu.Unlock()
		f.shutdown()
		return 0, errForwardsClosed
	}
	if l.forwards == nil {
		l.forwards = make(map[forwardKey]*localForward)
	}
	l.forwards[key] = f
	l.fwdMu.Unlock()

	f.start()
	return f.port(), nil
}

// forwardDied drops a forward whose SSH connection is gone, and with it the connection, so that the next read builds
// both again instead of reusing a dead one.
func (l *linux) forwardDied(f *localForward) {
	l.fwdMu.Lock()
	if l.forwards[f.key] == f {
		delete(l.forwards, f.key)
	}
	var dead *ssh.Communicator
	if l.fwdComm == f.comm {
		dead, l.fwdComm = l.fwdComm, nil
	}
	l.fwdMu.Unlock()

	f.shutdown()
	if dead != nil {
		_ = dead.Disconnect()
	}
}

// closeForwards ends every forward and their SSH connection, and waits until nothing of them is running. It is safe to
// call more than once; afterwards the connection opens no new forwards.
func (l *linux) closeForwards() {
	l.fwdMu.Lock()
	l.fwdClosed = true
	forwards, comm := l.forwards, l.fwdComm
	l.forwards, l.fwdComm = nil, nil
	l.fwdMu.Unlock()

	for _, f := range forwards {
		f.shutdown()
	}
	// A dial on a stalled connection only returns once the connection is closed, so this has to come before the wait.
	if comm != nil {
		_ = comm.Disconnect()
	}
	for _, f := range forwards {
		f.wait()
	}
}

func (lp *linuxPool) closeForwards() {
	lp.mut.Lock()
	// A connection that is added from now on starts closed, so a forward cannot open after the stop.
	lp.closed = true
	links := make([]*linux, 0, len(lp.pool)+1)
	if lp.def != nil {
		links = append(links, lp.def)
	}
	for _, group := range lp.pool {
		links = append(links, group.variants...)
	}
	lp.mut.Unlock()

	for _, l := range links {
		l.closeForwards()
	}
}

type localForward struct {
	key      forwardKey
	listener net.Listener
	comm     *ssh.Communicator
	onDead   func(*localForward)

	ctx    context.Context // ends when the forward shuts down
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
}

func newLocalForward(key forwardKey, listener net.Listener, comm *ssh.Communicator, onDead func(*localForward)) *localForward {
	ctx, cancel := context.WithCancel(context.Background())
	return &localForward{
		key: key, listener: listener, comm: comm, onDead: onDead,
		ctx: ctx, cancel: cancel, conns: make(map[net.Conn]struct{}),
	}
}

func (f *localForward) port() int { return f.listener.Addr().(*net.TCPAddr).Port }

func (f *localForward) start() {
	f.wg.Add(1)
	go f.accept()
}

// shutdown stops accepting and closes every connection. It does not wait, so it is safe to call from a connection's own
// goroutine.
func (f *localForward) shutdown() {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	conns := make([]net.Conn, 0, len(f.conns))
	for conn := range f.conns {
		conns = append(conns, conn)
	}
	f.mu.Unlock()

	f.cancel()
	_ = f.listener.Close()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

func (f *localForward) wait() { f.wg.Wait() }

// track registers conn so that shutdown closes it. It reports false once the forward is shut down.
func (f *localForward) track(conn net.Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return false
	}
	f.conns[conn] = struct{}{}
	return true
}

func (f *localForward) untrack(conn net.Conn) {
	f.mu.Lock()
	delete(f.conns, conn)
	f.mu.Unlock()
	_ = conn.Close()
}

func (f *localForward) accept() {
	defer f.wg.Done()

	var delay time.Duration
	for {
		conn, err := f.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || f.ctx.Err() != nil {
				return
			}
			delay = min(max(2*delay, forwardMinBackoff), forwardMaxBackoff)
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-f.ctx.Done():
				timer.Stop()
				return
			}
			continue
		}
		delay = 0

		f.wg.Add(1)
		go f.serve(conn)
	}
}

func (f *localForward) serve(lconn net.Conn) {
	defer f.wg.Done()
	if !f.track(lconn) {
		_ = lconn.Close()
		return
	}
	defer f.untrack(lconn)

	rconn, err := f.comm.Dial("tcp", f.remote())
	if err != nil {
		// A refused destination leaves the SSH connection, and the other forwards on it, intact.
		var refused *cryptossh.OpenChannelError
		if !errors.As(err, &refused) && f.ctx.Err() == nil {
			f.onDead(f)
		}
		return
	}
	if !f.track(rconn) {
		_ = rconn.Close()
		return
	}
	defer f.untrack(rconn)

	relay(lconn, rconn)
}

func (f *localForward) remote() string { return f.key.remote() }

// relay copies both ways. A clean end of one side only half-closes the other, so the reply to a request that was sent
// before closing still arrives; an error closes both sides.
func relay(a, b net.Conn) {
	var wg sync.WaitGroup
	pipe := func(dst, src net.Conn) {
		defer wg.Done()
		if _, err := io.Copy(dst, src); err != nil {
			_ = a.Close()
			_ = b.Close()
			return
		}
		if conn, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = conn.CloseWrite()
		}
	}
	wg.Add(2)
	go pipe(a, b)
	go pipe(b, a)
	wg.Wait()
}
