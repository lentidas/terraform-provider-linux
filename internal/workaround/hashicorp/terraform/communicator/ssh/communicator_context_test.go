package ssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/hashicorp/terraform/communicator/remote"
	"github.com/hashicorp/terraform/terraform"
	cryptossh "golang.org/x/crypto/ssh"
)

func TestConnectContextBoundsAndRefreshesAgentConnection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Windows SSH agent transport does not expose a closable socket")
	}

	agentDir, err := os.MkdirTemp("/tmp", "tf-agent-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(agentDir)
	agentPath := filepath.Join(agentDir, "agent.sock")
	agentListener, err := net.Listen("unix", agentPath)
	if err != nil {
		t.Fatal(err)
	}
	defer agentListener.Close()

	agentConnections := make(chan net.Conn, 4)
	agentDone := make(chan struct{})
	go func() {
		defer close(agentDone)
		for {
			conn, err := agentListener.Accept()
			if err != nil {
				return
			}
			agentConnections <- conn
			go func() {
				_, _ = io.Copy(io.Discard, conn)
				_ = conn.Close()
			}()
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", agentPath)

	hostListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hostListener.Close()
	host, portText, err := net.SplitHostPort(hostListener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	hostDone := make(chan struct{})
	go func() {
		defer close(hostDone)
		for {
			conn, err := hostListener.Accept()
			if err != nil {
				return
			}
			go func() {
				_, _ = io.Copy(io.Discard, conn)
				_ = conn.Close()
			}()
		}
	}()

	comm, err := NewNoPty(&terraform.InstanceState{Ephemeral: terraform.EphemeralState{ConnInfo: map[string]string{
		"host": host, "port": strconv.Itoa(port), "user": "test", "agent": "true", "timeout": "100ms",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer comm.Disconnect()
	if comm.config.sshAgent != nil {
		t.Fatal("New connected to the agent before the timeout starts")
	}
	select {
	case <-agentConnections:
		t.Fatal("New connected to the agent before ConnectContext")
	case <-time.After(20 * time.Millisecond):
	}

	for attempt := 0; attempt < 2; attempt++ {
		start := time.Now()
		err := comm.ConnectContext(context.Background(), nil)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("ConnectContext error = %v, want deadline exceeded", err)
		}
		if elapsed := time.Since(start); elapsed >= time.Second {
			t.Fatalf("ConnectContext took %s, want less than 1s", elapsed)
		}
		select {
		case <-agentConnections:
		case <-time.After(time.Second):
			t.Fatalf("attempt %d did not establish an agent connection", attempt+1)
		}
	}
	if err := agentListener.Close(); err != nil {
		t.Fatal(err)
	}
	<-agentDone
	if err := hostListener.Close(); err != nil {
		t.Fatal(err)
	}
	<-hostDone
}

func TestStartContextCancellationBoundsReconnect(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	host, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := cryptossh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	serverConfig := &cryptossh.ServerConfig{NoClientAuth: true}
	serverConfig.AddHostKey(signer)

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				server, channels, requests, err := cryptossh.NewServerConn(conn, serverConfig)
				if err != nil {
					return
				}
				defer server.Close()
				go cryptossh.DiscardRequests(requests)
				for range channels {
					// Leave channel opens unanswered to block the client's NewSession call.
				}
			}()
		}
	}()

	comm, err := NewNoPty(&terraform.InstanceState{Ephemeral: terraform.EphemeralState{ConnInfo: map[string]string{
		"host": host, "port": strconv.Itoa(port), "user": "test", "agent": "false", "timeout": "5s",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer comm.Disconnect()

	if err := comm.ConnectContext(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = comm.StartContext(ctx, &remote.Cmd{Command: "true"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("StartContext error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("StartContext took %s, want less than 1s", elapsed)
	}

	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	<-serverDone
}

func TestStartContextCancellationUnblocksStalledCommand(t *testing.T) {
	t.Run("running", func(t *testing.T) { testStalledCommand(t, true) })
	t.Run("unacknowledged", func(t *testing.T) { testStalledCommand(t, false) })
}

// With answerRequests false the server never acknowledges the command, as a stalled host would.
func testStalledCommand(t *testing.T, answerRequests bool) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	host, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := cryptossh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	serverConfig := &cryptossh.ServerConfig{NoClientAuth: true}
	serverConfig.AddHostKey(signer)

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		server, channels, requests, err := cryptossh.NewServerConn(conn, serverConfig)
		if err != nil {
			return
		}
		defer server.Close()
		go cryptossh.DiscardRequests(requests)
		for newChannel := range channels {
			channel, channelRequests, err := newChannel.Accept()
			if err != nil {
				return
			}
			defer channel.Close()
			go func() {
				// The command is accepted and never finishes.
				for req := range channelRequests {
					if req.WantReply && answerRequests {
						_ = req.Reply(true, nil)
					}
				}
			}()
		}
	}()

	comm, err := NewNoPty(&terraform.InstanceState{Ephemeral: terraform.EphemeralState{ConnInfo: map[string]string{
		"host": host, "port": portText, "user": "test", "agent": "false", "timeout": "5s",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer comm.Disconnect()
	if err := comm.ConnectContext(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	cmd := &remote.Cmd{Command: "sleep 1000"}
	started := make(chan error, 1)
	go func() { started <- comm.StartContext(ctx, cmd) }()
	var startErr error
	select {
	case startErr = <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("StartContext still blocked after the context expired")
	}
	if !answerRequests {
		if !errors.Is(startErr, context.DeadlineExceeded) {
			t.Fatalf("StartContext error = %v, want deadline exceeded", startErr)
		}
		return
	}
	if startErr != nil {
		t.Fatal(startErr)
	}

	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err := <-waited:
		if err == nil {
			t.Fatal("Wait returned no error for a command stopped by its context")
		}
		var exitErr *remote.ExitError
		if !errors.As(err, &exitErr) || exitErr.Err == nil {
			t.Fatalf("Wait error = %v, want a transport error without exit status", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Wait still blocked after the context expired")
	}
}

func TestConnectToAgentContextHonorsCancelledContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Windows SSH agent transport does not expose a closable socket")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "missing.sock"))

	_, err := connectToAgentContext(ctx, &connectionInfo{Agent: true})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("connectToAgentContext error = %v, want canceled", err)
	}
}

func TestDialWithoutConnectionReturnsError(t *testing.T) {
	comm, err := NewNoPty(&terraform.InstanceState{Ephemeral: terraform.EphemeralState{ConnInfo: map[string]string{
		"host": "127.0.0.1", "port": "22", "user": "test", "agent": "false",
	}}})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := comm.Dial("tcp", "127.0.0.1:80"); err == nil {
		t.Fatal("Dial on a communicator that never connected returned no error")
	}
	if err := comm.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if _, err := comm.Dial("tcp", "127.0.0.1:80"); err == nil {
		t.Fatal("Dial on a disconnected communicator returned no error")
	}
}
