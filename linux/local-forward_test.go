package linux

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

// forwardFixture is an SSH server that only opens direct-tcpip channels, in front of a TCP server that answers
// "got:<everything it read>" once the client stops writing. That reply is only sent after a half-close, so a relay that
// does not half-close hangs on it.
type forwardFixture struct {
	t          *testing.T
	l          *linux
	target     net.Listener
	listener   net.Listener
	handshakes atomic.Int32
	wg         sync.WaitGroup

	mu    sync.Mutex
	conns []net.Conn
}

func newForwardFixture(t *testing.T) *forwardFixture {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(key)
	require.NoError(t, err)
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)

	f := &forwardFixture{t: t}
	f.target, err = net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	f.listener, err = net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	host, port, err := net.SplitHostPort(f.listener.Addr().String())
	require.NoError(t, err)
	f.l = &linux{connInfo: map[string]string{
		"host": host, "port": port, "user": "test", "agent": "false", "timeout": "5s",
		"host_key": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))),
	}}

	f.wg.Add(2)
	go f.serveTarget()
	go f.serveSSH(config)
	t.Cleanup(func() {
		f.l.closeForwards()
		_ = f.listener.Close()
		_ = f.target.Close()
		f.dropConnections()
		done := make(chan struct{})
		go func() { f.wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("test servers did not stop")
		}
	})
	return f
}

func (f *forwardFixture) serveTarget() {
	defer f.wg.Done()
	for {
		conn, err := f.target.Accept()
		if err != nil {
			return
		}
		f.wg.Add(1)
		go func() {
			defer f.wg.Done()
			defer conn.Close()
			data, err := io.ReadAll(conn)
			if err != nil {
				return
			}
			_, _ = io.WriteString(conn, "got:"+string(data))
		}()
	}
}

func (f *forwardFixture) serveSSH(config *ssh.ServerConfig) {
	defer f.wg.Done()
	for {
		conn, err := f.listener.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conns = append(f.conns, conn)
		f.mu.Unlock()
		f.wg.Add(1)
		go func() {
			defer f.wg.Done()
			defer conn.Close()
			server, channels, requests, err := ssh.NewServerConn(conn, config)
			if err != nil {
				return
			}
			defer server.Close()
			f.handshakes.Add(1)
			go ssh.DiscardRequests(requests)
			for incoming := range channels {
				f.wg.Add(1)
				go f.direct(incoming)
			}
		}()
	}
}

func (f *forwardFixture) direct(incoming ssh.NewChannel) {
	defer f.wg.Done()
	if incoming.ChannelType() != "direct-tcpip" {
		_ = incoming.Reject(ssh.UnknownChannelType, "only direct-tcpip is served")
		return
	}
	var payload struct {
		Host       string
		Port       uint32
		OriginHost string
		OriginPort uint32
	}
	if err := ssh.Unmarshal(incoming.ExtraData(), &payload); err != nil {
		_ = incoming.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	upstream, err := net.Dial("tcp", net.JoinHostPort(payload.Host, strconv.Itoa(int(payload.Port))))
	if err != nil {
		_ = incoming.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	defer upstream.Close()
	channel, requests, err := incoming.Accept()
	if err != nil {
		return
	}
	defer channel.Close()
	go ssh.DiscardRequests(requests)

	var copies sync.WaitGroup
	copies.Add(2)
	go func() {
		defer copies.Done()
		_, _ = io.Copy(upstream, channel)
		_ = upstream.(*net.TCPConn).CloseWrite()
	}()
	go func() {
		defer copies.Done()
		_, _ = io.Copy(channel, upstream)
		_ = channel.CloseWrite()
	}()
	copies.Wait()
}

// dropConnections cuts every SSH transport, as a network failure would.
func (f *forwardFixture) dropConnections() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, conn := range f.conns {
		_ = conn.Close()
	}
	f.conns = nil
}

func (f *forwardFixture) key(t *testing.T, localPort int) forwardKey {
	t.Helper()
	host, port, err := net.SplitHostPort(f.target.Addr().String())
	require.NoError(t, err)
	remotePort, err := strconv.Atoi(port)
	require.NoError(t, err)
	return forwardKey{localHost: "127.0.0.1", localPort: localPort, remoteHost: host, remotePort: remotePort}
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// exchange sends msg through the forward, half-closes, and returns the reply.
func exchange(t *testing.T, port int, msg string) string {
	t.Helper()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 2*time.Second)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	_, err = io.WriteString(conn, msg)
	require.NoError(t, err)
	require.NoError(t, conn.(*net.TCPConn).CloseWrite())
	reply, err := io.ReadAll(conn)
	require.NoError(t, err)
	return string(reply)
}

// The context of a Read ends when Read returns, but the forward has to keep serving whatever uses it afterwards.
func TestLocalForwardOutlivesTheContextOfTheRead(t *testing.T) {
	f := newForwardFixture(t)
	ctx, cancel := context.WithCancel(t.Context())

	port, err := f.l.lforwardTCP(ctx, f.key(t, 0))
	require.NoError(t, err)
	cancel()

	require.Equal(t, "got:hello", exchange(t, port, "hello"))
}

func TestLocalForwardRepeatedReadsShareOneForward(t *testing.T) {
	f := newForwardFixture(t)
	fixed := f.key(t, freeLocalPort(t))
	ephemeral := f.key(t, 0)

	for name, key := range map[string]forwardKey{"explicit port": fixed, "port 0": ephemeral} {
		t.Run(name, func(t *testing.T) {
			first, err := f.l.lforwardTCP(t.Context(), key)
			require.NoError(t, err)
			second, err := f.l.lforwardTCP(t.Context(), key)
			require.NoError(t, err)
			require.Equal(t, first, second, "a repeated read must reuse the listener")
			require.Equal(t, "got:x", exchange(t, second, "x"))
		})
	}
	require.EqualValues(t, 1, f.handshakes.Load(), "forwards of one connection share one SSH connection")
}

func TestLocalForwardConcurrentReadsShareOneForward(t *testing.T) {
	f := newForwardFixture(t)
	key := f.key(t, 0)

	ports := make([]int, 8)
	var wg sync.WaitGroup
	for i := range ports {
		wg.Add(1)
		go func() {
			defer wg.Done()
			port, err := f.l.lforwardTCP(t.Context(), key)
			if err != nil {
				t.Error(err)
			}
			ports[i] = port
		}()
	}
	wg.Wait()

	for _, port := range ports {
		require.Equal(t, ports[0], port)
	}
	require.EqualValues(t, 1, f.handshakes.Load())
}

func TestLocalForwardCloseStopsEverythingAndFreesThePort(t *testing.T) {
	f := newForwardFixture(t)
	port, err := f.l.lforwardTCP(t.Context(), f.key(t, freeLocalPort(t)))
	require.NoError(t, err)

	// A connection that is still open when the forward closes.
	idle, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	require.NoError(t, err)
	defer idle.Close()
	require.Equal(t, "got:ping", exchange(t, port, "ping"))

	closed := make(chan struct{})
	go func() { f.l.closeForwards(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the forwards did not return")
	}

	require.NoError(t, idle.SetReadDeadline(time.Now().Add(2*time.Second)))
	_, err = idle.Read(make([]byte, 1))
	require.Error(t, err, "the open connection must end")
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	require.NoError(t, err, "the port must be free again")
	require.NoError(t, listener.Close())

	f.l.closeForwards() // must be idempotent
	_, err = f.l.lforwardTCP(t.Context(), f.key(t, 0))
	require.Error(t, err, "a closed connection must not open new forwards")
}

// The remote end refusing one destination says nothing about the SSH connection, so the other forwards must stay up.
func TestLocalForwardRefusedDestinationKeepsTheForward(t *testing.T) {
	f := newForwardFixture(t)
	key := f.key(t, 0)
	key.remotePort = freeLocalPort(t)

	port, err := f.l.lforwardTCP(t.Context(), key)
	require.NoError(t, err)

	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	reply, err := io.ReadAll(conn)
	var timeout net.Error
	require.False(t, errors.As(err, &timeout) && timeout.Timeout(), "a refused destination must end the connection")
	require.Empty(t, reply)

	again, err := f.l.lforwardTCP(t.Context(), key)
	require.NoError(t, err)
	require.Equal(t, port, again, "the forward must still be registered")
	require.EqualValues(t, 1, f.handshakes.Load())
}

// A forward whose SSH connection is gone removes itself, so the next read builds a new one instead of reusing a dead one.
func TestLocalForwardReplacesItselfAfterTheTransportDrops(t *testing.T) {
	f := newForwardFixture(t)
	key := f.key(t, freeLocalPort(t))
	port, err := f.l.lforwardTCP(t.Context(), key)
	require.NoError(t, err)
	require.Equal(t, "got:a", exchange(t, port, "a"))

	f.dropConnections()
	require.Eventually(t, func() bool {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
		if err != nil {
			return true // the dead forward closed its listener
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		_, _ = io.Copy(io.Discard, conn)
		return false
	}, 5*time.Second, 50*time.Millisecond)

	require.Eventually(t, func() bool {
		next, err := f.l.lforwardTCP(t.Context(), key)
		return err == nil && next == port
	}, 5*time.Second, 50*time.Millisecond, "the next read must rebuild the forward")
	require.Equal(t, "got:b", exchange(t, port, "b"))
	require.EqualValues(t, 2, f.handshakes.Load(), "the rebuilt forward must use a new SSH connection")
}

func TestLocalForwardDataSourceReusesTheForwardAndReportsItsPort(t *testing.T) {
	f := newForwardFixture(t)
	pool := &linuxPool{def: f.l, pool: make(map[string]*linux)}
	ds := localforwardDataSource()
	key := f.key(t, 0)
	config := map[string]interface{}{
		"remote_host": key.remoteHost, "remote_port": key.remotePort, "local_host": "127.0.0.1",
	}

	read := func(ctx context.Context) *schema.ResourceData {
		rd := schema.TestResourceDataRaw(t, ds.Schema, config)
		diags := ds.ReadContext(ctx, rd, pool)
		require.False(t, diags.HasError(), "%v", diags)
		return rd
	}
	ctx, cancel := context.WithCancel(t.Context())
	first := read(ctx)
	cancel()
	second := read(t.Context())

	port, ok := first.Get("port").(int)
	require.True(t, ok)
	require.NotZero(t, port, "the data source must report the port that was bound")
	require.Equal(t, port, second.Get("port"))
	require.Equal(t, "127.0.0.1", second.Get("host"))
	require.Equal(t, "got:data", exchange(t, port, "data"))
}

// The only stop signal of the SDK reaches the provider through the context of its configuration.
func TestProviderStopClosesTheLocalForwards(t *testing.T) {
	f := newForwardFixture(t)
	p := Provider()
	stop, cancel := context.WithCancel(t.Context())
	defer cancel()

	rd := schema.TestResourceDataRaw(t, p.Schema, map[string]interface{}{
		"host": f.l.connInfo["host"], "port": f.l.connInfo["port"], "user": "test", "agent": false,
		"host_key": f.l.connInfo["host_key"],
	})
	meta, diags := p.ConfigureContextFunc(context.WithValue(t.Context(), schema.StopContextKey, stop), rd)
	require.False(t, diags.HasError(), "%v", diags)
	pool := meta.(*linuxPool)
	port, err := pool.def.lforwardTCP(t.Context(), f.key(t, freeLocalPort(t)))
	require.NoError(t, err)
	require.Equal(t, "got:up", exchange(t, port, "up"))

	cancel()
	require.Eventually(t, func() bool {
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			return false
		}
		_ = listener.Close()
		return true
	}, 5*time.Second, 20*time.Millisecond, "the port must be free once the provider is stopped")
}

// Without local_host the forward must not be reachable from other machines.
func TestLocalForwardDataSourceListensOnLoopbackByDefault(t *testing.T) {
	f := newForwardFixture(t)
	pool := &linuxPool{def: f.l, pool: make(map[string]*linux)}
	ds := localforwardDataSource()
	key := f.key(t, 0)

	rd := schema.TestResourceDataRaw(t, ds.Schema, map[string]interface{}{
		"remote_host": key.remoteHost, "remote_port": key.remotePort,
	})
	diags := ds.ReadContext(t.Context(), rd, pool)
	require.False(t, diags.HasError(), "%v", diags)

	require.Equal(t, "127.0.0.1", rd.Get("host"))
	pool.def.fwdMu.Lock()
	defer pool.def.fwdMu.Unlock()
	require.Len(t, pool.def.forwards, 1)
	for _, forward := range pool.def.forwards {
		require.True(t, forward.listener.Addr().(*net.TCPAddr).IP.IsLoopback(), "listening on %s", forward.listener.Addr())
	}
}
