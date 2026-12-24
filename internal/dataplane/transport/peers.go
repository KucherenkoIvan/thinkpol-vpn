package transport

import (
	"fmt"
	"slices"
	"sync"
	"time"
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
	// Until is when the table drops the link; zero is never.
	Until time.Time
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

// PeerTable has no timer: whoever holds one calls DropExpired now and then.
type PeerTable struct {
	mu      sync.Mutex
	links   []PeerLink
	changed chan struct{}
}

func NewPeerTable(links ...PeerLink) *PeerTable {
	t := &PeerTable{changed: make(chan struct{})}
	t.Set(links)
	return t
}

func (t *PeerTable) Set(links []PeerLink) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.setLocked(links)
}

func (t *PeerTable) setLocked(links []PeerLink) {
	t.links = slices.DeleteFunc(slices.Clone(links), expired)
	close(t.changed)
	t.changed = make(chan struct{})
}

// DropExpired changes the table only if a link's time is over.
func (t *PeerTable) DropExpired() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if slices.ContainsFunc(t.links, expired) {
		t.setLocked(t.links)
	}
}

func expired(pl PeerLink) bool { return !pl.Until.IsZero() && !time.Now().Before(pl.Until) }

func (t *PeerTable) Snapshot() ([]PeerLink, <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.links, t.changed
}
