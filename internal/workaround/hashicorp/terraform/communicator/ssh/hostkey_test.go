package ssh

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func testPublicKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// The host key is matched against "host:port", and the default port is written differently in a known_hosts file than
// any other, so both have to be checked.
func TestHostKeyIsVerifiedOnTheDefaultAndOnOtherPorts(t *testing.T) {
	good, bad := testPublicKey(t), testPublicKey(t)
	authorized := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(good)))

	for _, port := range []string{"22", "2222"} {
		t.Run(port, func(t *testing.T) {
			host := net.JoinHostPort("198.51.100.7", port)
			config, err := buildSSHClientConfig(sshClientConfigOpts{user: "test", host: host, hostKey: authorized})
			if err != nil {
				t.Fatal(err)
			}
			remote, err := net.ResolveTCPAddr("tcp", host)
			if err != nil {
				t.Fatal(err)
			}

			if err := config.HostKeyCallback(host, remote, good); err != nil {
				t.Errorf("the configured key was rejected: %v", err)
			}
			if err := config.HostKeyCallback(host, remote, bad); err == nil {
				t.Error("a different key was accepted")
			}
		})
	}
}
