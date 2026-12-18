package linux

import (
	"maps"
	"sync"
)

type linuxPool struct {
	mut sync.Mutex

	def    *linux
	pool   map[string]*linuxGroup
	closed bool
}

// linuxGroup holds the connections of one provider_override id. An object can carry other settings than another one
// with the same id, for example while the settings change and a replaced object is destroyed with the old ones, so each
// distinct set of settings gets its own connection. They share one lock because they reach the same host.
type linuxGroup struct {
	commMutex sync.Mutex
	variants  []*linux
}

// getOrSet returns the connection for these settings, which is shared by every object that uses the same id and the
// same settings.
func (lp *linuxPool) getOrSet(id string, connInfo map[string]string) *linux {
	lp.mut.Lock()
	defer lp.mut.Unlock()

	if lp.pool == nil {
		lp.pool = make(map[string]*linuxGroup)
	}
	group, ok := lp.pool[id]
	if !ok {
		group = &linuxGroup{}
		lp.pool[id] = group
	}
	for _, l := range group.variants {
		if maps.Equal(l.connInfo, connInfo) {
			return l
		}
	}

	l := &linux{connInfo: maps.Clone(connInfo), shared: &group.commMutex, fwdClosed: lp.closed}
	group.variants = append(group.variants, l)
	return l
}
