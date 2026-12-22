package transport

import (
	"fmt"
	"slices"
	"sync"
)

// PeerLink is what the map gives the listening end of one link.
type PeerLink struct {
	Peer Identity
	// Verifier checks the dialer's credential: for a symmetric transport it is
	// the shared secret itself.
	Verifier []byte
	Settings []byte
	// Shaping is of what the listening end sends.
	Shaping Shaping
}

type PeerError struct {
	Peer Identity
	Err  error
}

func (e PeerError) Error() string { return fmt.Sprintf("peer %s: %v", e.Peer, e.Err) }

func (e PeerError) Unwrap() error { return e.Err }

// Peers is a listener's table of the links it accepts. Whoever merges several
// spaces' tables must stamp each link's Space from the map it came from, never
// from the map's contents.
type Peers interface {
	// Snapshot's channel is closed once the table changes. Callers must not
	// modify the slice.
	Snapshot() ([]PeerLink, <-chan struct{})
}

type PeerTable struct {
	mu      sync.Mutex
	links   []PeerLink
	changed chan struct{}
}

func NewPeerTable(links ...PeerLink) *PeerTable {
	return &PeerTable{links: slices.Clone(links), changed: make(chan struct{})}
}

func (t *PeerTable) Set(links []PeerLink) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.links = slices.Clone(links)
	close(t.changed)
	t.changed = make(chan struct{})
}

func (t *PeerTable) Snapshot() ([]PeerLink, <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.links, t.changed
}
