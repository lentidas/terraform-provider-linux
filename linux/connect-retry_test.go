package linux

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"maps"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func newRetryTarget(t *testing.T, f *forwardFixture) *linux {
	t.Helper()
	l := &linux{connInfo: maps.Clone(f.l.connInfo)}
	t.Cleanup(func() {
		if l.comm != nil {
			_ = l.comm.Disconnect()
		}
	})
	return l
}

// A refused connection says nothing about the next attempt, such as a host that was not ready yet.
func TestCommunicatorConnectsAgainAfterAFailedAttempt(t *testing.T) {
	f := newForwardFixture(t)
	l := newRetryTarget(t, f)
	goodKey := l.connInfo["host_key"]
	_, other, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(other)
	require.NoError(t, err)
	l.connInfo["host_key"] = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))

	_, err = l.communicator(t.Context())
	require.Error(t, err)

	l.connInfo["host_key"] = goodKey
	comm, err := l.communicator(t.Context())
	require.NoError(t, err, "a failed attempt must not be remembered")
	require.NotNil(t, comm)
}

// The context of the operation that happens to connect first must not decide the outcome for the ones after it.
func TestCommunicatorIgnoresTheCancellationOfAnEarlierCaller(t *testing.T) {
	f := newForwardFixture(t)
	l := newRetryTarget(t, f)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := l.communicator(cancelled)
	require.ErrorIs(t, err, context.Canceled)

	_, err = l.communicator(t.Context())
	require.NoError(t, err)
}

func TestCommunicatorConnectsOnceForConcurrentCallers(t *testing.T) {
	f := newForwardFixture(t)
	l := newRetryTarget(t, f)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := l.communicator(t.Context()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	require.EqualValues(t, 1, f.handshakes.Load())
}

// A host that does not answer costs the whole timeout once; the operations after it must not each wait for it again.
func TestCommunicatorRemembersAnUnreachableHost(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var accepted atomic.Int32
	var held sync.WaitGroup
	held.Add(1)
	go func() {
		defer held.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); held.Wait() })
	host, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	l := &linux{connInfo: map[string]string{
		"host": host, "port": port, "user": "test", "agent": "false", "timeout": "300ms",
		"skip_host_key_verification": "true",
	}}

	_, err = l.communicator(t.Context())
	require.ErrorIs(t, err, context.DeadlineExceeded)

	start := time.Now()
	_, err = l.communicator(t.Context())
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 100*time.Millisecond, "the second operation must not wait for the timeout again")
	require.EqualValues(t, 1, accepted.Load())
}
