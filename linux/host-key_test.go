package linux

import (
	"crypto/ed25519"
	"crypto/rand"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

// connectWith connects to the forward fixture with its connection settings changed by edit.
func connectWith(t *testing.T, f *forwardFixture, edit func(map[string]string)) error {
	t.Helper()
	connInfo := maps.Clone(f.l.connInfo)
	edit(connInfo)
	l := &linux{connInfo: connInfo}
	t.Cleanup(func() {
		if l.comm != nil {
			_ = l.comm.Disconnect()
		}
	})
	ctx := t.Context()
	_, err := l.communicator(ctx)
	return err
}

func TestConnectRequiresAHostKeyByDefault(t *testing.T) {
	f := newForwardFixture(t)

	err := connectWith(t, f, func(c map[string]string) { delete(c, "host_key") })

	require.ErrorContains(t, err, "host_key")
	require.ErrorContains(t, err, "skip_host_key_verification")
	require.Zero(t, f.handshakes.Load(), "the host must not be contacted without a way to verify it")
}

func TestConnectRejectsAWrongHostKey(t *testing.T) {
	f := newForwardFixture(t)
	_, other, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(other)
	require.NoError(t, err)

	start := time.Now()
	err = connectWith(t, f, func(c map[string]string) {
		c["host_key"] = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	})

	require.Error(t, err)
	require.Less(t, time.Since(start), 3*time.Second, "a key that does not match is not a reason to retry")
}

func TestConnectAcceptsTheRightHostKey(t *testing.T) {
	f := newForwardFixture(t)

	require.NoError(t, connectWith(t, f, func(map[string]string) {}))
	require.EqualValues(t, 1, f.handshakes.Load())
}

func TestConnectSkipsVerificationWhenAsked(t *testing.T) {
	f := newForwardFixture(t)

	err := connectWith(t, f, func(c map[string]string) {
		delete(c, "host_key")
		c["skip_host_key_verification"] = "true"
	})

	require.NoError(t, err)
	require.EqualValues(t, 1, f.handshakes.Load())
}

// Skipping and verifying contradict each other, and silently preferring one would hide a mistake.
func TestConnectRefusesToSkipVerificationWithAHostKey(t *testing.T) {
	for _, attr := range []string{"host_key", "bastion_host_key"} {
		t.Run(attr, func(t *testing.T) {
			f := newForwardFixture(t)

			err := connectWith(t, f, func(c map[string]string) {
				c["skip_host_key_verification"] = "true"
				key := c["host_key"]
				delete(c, "host_key")
				c[attr] = key
			})

			require.ErrorContains(t, err, "skip_host_key_verification")
			require.ErrorContains(t, err, attr)
			require.Zero(t, f.handshakes.Load())
		})
	}
}

// The setting has to reach the connection from the provider block and from a provider_override block.
func TestSkipHostKeyVerificationReachesTheConnection(t *testing.T) {
	p := Provider()
	rd := schema.TestResourceDataRaw(t, p.Schema, map[string]interface{}{
		"host": "192.0.2.1", "skip_host_key_verification": true,
	})
	l, err := newLinuxFromSchema(rd)
	require.NoError(t, err)
	require.Equal(t, "true", l.connInfo["skip_host_key_verification"])

	res := scriptResource()
	rd = schema.TestResourceDataRaw(t, res.Schema, map[string]interface{}{
		"lifecycle_commands": []interface{}{map[string]interface{}{"create": "true", "read": "true", "delete": "true"}},
		"provider_override": []interface{}{map[string]interface{}{
			"id": "x", "host": "192.0.2.1", "skip_host_key_verification": true,
		}},
	})
	override, err := getLinux(&linuxPool{def: l, pool: make(map[string]*linux)}, rd)
	require.NoError(t, err)
	require.Equal(t, "true", override.connInfo["skip_host_key_verification"])
}
