package p2p

import (
	"encoding/json"
	"net/netip"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// rememberFor is how long the last way to a peer is worth a try after it closed.
const rememberFor = 24 * time.Hour

// remembered is the last way between this node and a peer. Both ends keep its
// secret, so either finds the other's next packets genuine.
type remembered struct {
	Secret []byte         `json:"secret"`
	Port   uint16         `json:"port"` // of this end's socket
	Far    netip.AddrPort `json:"far"`
	// Gone is when it was first seen closed; zero while a link is on it.
	Gone time.Time `json:"gone,omitzero"`
}

func (r remembered) over() bool { return !r.Gone.IsZero() && time.Since(r.Gone) >= rememberFor }

type memory struct {
	mu    sync.Mutex
	store Memory
	// Dialed are by the overlay address asked, Taken by the peer's node id.
	Dialed map[string]remembered `json:"dialed"`
	Taken  map[string]remembered `json:"taken"`
}

func (m *memory) load(store Memory) {
	m.store = store
	if store == nil {
		return
	}
	if b := store.Load(); json.Unmarshal(b, m) != nil {
		m.Dialed, m.Taken = nil, nil
	}
	if m.Dialed == nil {
		m.Dialed = map[string]remembered{}
	}
	if m.Taken == nil {
		m.Taken = map[string]remembered{}
	}
	// Whatever was open closed with the last process.
	for _, of := range []map[string]remembered{m.Dialed, m.Taken} {
		for key, r := range of {
			if r.Gone.IsZero() {
				r.Gone = time.Now()
			}
			of[key] = r
		}
	}
	if len(m.Dialed)+len(m.Taken) > 0 {
		m.save()
	}
}

// save needs m.mu held, or nobody else to know m.
func (m *memory) save() {
	for _, of := range []map[string]remembered{m.Dialed, m.Taken} {
		for key, r := range of {
			if r.over() {
				delete(of, key)
			}
		}
	}
	if b, err := json.Marshal(m); err == nil {
		m.store.Save(b)
	}
}

// get is of a way that no link is on: its day begins, if it hasn't. Once that is over
// it is forgotten.
func (m *memory) get(of *map[string]remembered, key string) (remembered, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := (*of)[key]
	switch {
	case ok && r.Gone.IsZero():
		r.Gone = time.Now()
		(*of)[key] = r
		m.save()
	case ok && r.over():
		m.save()
		return remembered{}, false
	}
	return r, ok
}

// set with the zero remembered forgets.
func (m *memory) set(of *map[string]remembered, key string, r remembered) {
	if m.store == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.Port == 0 {
		delete(*of, key)
	} else {
		(*of)[key] = r
	}
	m.save()
}

func (m *memory) dialed(peer netip.Addr) (remembered, bool) { return m.get(&m.Dialed, peer.String()) }

func (m *memory) setDialed(peer netip.Addr, r remembered) { m.set(&m.Dialed, peer.String(), r) }

// A place's link is good for one connection: its machine comes in under the same id.
func (m *memory) taken(from transport.Identity) (remembered, bool) {
	if from.Place {
		return remembered{}, false
	}
	return m.get(&m.Taken, from.Node.String())
}

func (m *memory) setTaken(from transport.Identity, r remembered) {
	if from.Place {
		return
	}
	m.set(&m.Taken, from.Node.String(), r)
}
