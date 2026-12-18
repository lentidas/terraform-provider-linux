package linux

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/stretchr/testify/require"
)

func newTestPool(def *linux) *linuxPool {
	return &linuxPool{def: def}
}

// overrideData is the resource data of an object with a provider_override block, which is what getLinux reads.
func overrideData(t *testing.T, override map[string]interface{}) *schema.ResourceData {
	t.Helper()
	res := scriptResource()
	return schema.TestResourceDataRaw(t, res.Schema, map[string]interface{}{
		"lifecycle_commands": []interface{}{map[string]interface{}{"create": "true", "read": "true", "delete": "true"}},
		"provider_override":  []interface{}{override},
	})
}

func mustGetLinux(t *testing.T, pool *linuxPool, override map[string]interface{}) *linux {
	t.Helper()
	l, err := getLinux(pool, overrideData(t, override))
	require.NoError(t, err)
	return l
}

// A stored override and a configured one can name the same host with different settings in one apply, for example when a
// resource is replaced while the settings change.
func TestPoolKeepsAConnectionPerSetOfSettings(t *testing.T) {
	old := map[string]interface{}{"id": "host", "host": "192.0.2.1", "port": 22}
	changed := map[string]interface{}{"id": "host", "host": "192.0.2.1", "port": 2222}

	for name, order := range map[string][]map[string]interface{}{
		"old then new": {old, changed},
		"new then old": {changed, old},
	} {
		t.Run(name, func(t *testing.T) {
			pool := newTestPool(&linux{})

			first := mustGetLinux(t, pool, order[0])
			second := mustGetLinux(t, pool, order[1])

			require.NotSame(t, first, second, "different settings must not share a connection")
			require.Same(t, first, mustGetLinux(t, pool, order[0]), "equal settings must share one")
			require.Same(t, second, mustGetLinux(t, pool, order[1]))
		})
	}
}

func TestPoolDoesNotShareConnectionsBetweenIds(t *testing.T) {
	pool := newTestPool(&linux{})
	a := mustGetLinux(t, pool, map[string]interface{}{"id": "a", "host": "192.0.2.1"})
	b := mustGetLinux(t, pool, map[string]interface{}{"id": "b", "host": "192.0.2.1"})

	require.NotSame(t, a, b)
}

// Commands to one host have to run one at a time, whichever connection they use.
func TestPoolConnectionsOfOneIdShareTheLock(t *testing.T) {
	pool := newTestPool(&linux{})
	a := mustGetLinux(t, pool, map[string]interface{}{"id": "host", "host": "192.0.2.1", "port": 22})
	b := mustGetLinux(t, pool, map[string]interface{}{"id": "host", "host": "192.0.2.1", "port": 2222})
	other := mustGetLinux(t, pool, map[string]interface{}{"id": "other", "host": "192.0.2.2"})

	unlock, err := a.lock(t.Context())
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err = b.lock(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded, "a variant of the same id must wait")

	unlockOther, err := other.lock(t.Context())
	require.NoError(t, err, "another id must not wait")
	unlockOther()

	unlock()
	unlockB, err := b.lock(t.Context())
	require.NoError(t, err, "the lock must stay usable after a waiter gave up")
	unlockB()
}

func TestPoolStopClosesTheForwardsOfEveryVariant(t *testing.T) {
	f := newForwardFixture(t)
	pool := newTestPool(f.l)
	override := func(timeout string) map[string]interface{} {
		return map[string]interface{}{
			"id": "host", "host": f.l.connInfo["host"], "port": mustAtoi(t, f.l.connInfo["port"]), "user": "test",
			"agent": false, "host_key": f.l.connInfo["host_key"], "timeout": timeout,
		}
	}
	a := mustGetLinux(t, pool, override("5s"))
	b := mustGetLinux(t, pool, override("6s"))
	require.NotSame(t, a, b)

	portA, err := a.lforwardTCP(t.Context(), f.key(t, freeLocalPort(t)))
	require.NoError(t, err)
	portB, err := b.lforwardTCP(t.Context(), f.key(t, freeLocalPort(t)))
	require.NoError(t, err)

	pool.closeForwards()

	for _, port := range []int{portA, portB} {
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		require.NoError(t, err, "port %d must be free again", port)
		require.NoError(t, listener.Close())
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	require.NoError(t, err)
	return n
}
