package path_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// twoMaps are a dialer whose map replaced its credentials and a far end, each of
// its two endpoints a transport of its own, that has the maps it is given.
type twoMaps struct {
	f         *fabric
	from, to  string
	until     time.Time
	endpoints []*transport.PeerTable
}

func credential(age string, i int) []byte { return []byte(fmt.Sprint(age, " secret ", i)) }

// farEnd gives the far end the map before ("old") or the dialer's ("new").
func (m *twoMaps) farEnd(which string) {
	peer := transport.Identity{Node: id(m.from)}
	for i, t := range m.endpoints {
		if which == "old" {
			t.Set([]transport.PeerLink{{Peer: peer, Verifier: credential("old", i)}})
		} else {
			t.Set([]transport.PeerLink{{Peer: peer, Verifier: credential("new", i)}, {Peer: peer, Verifier: credential("old", i), Until: m.until}})
		}
	}
}

func newTwoMaps(f *fabric, from, to, farEnd string, until time.Time) *twoMaps {
	m := &twoMaps{f: f, from: from, to: to, until: until}
	link := path.Link{Node: id(to)}
	for i, name := range []string{"one", "other"} {
		addr := fmt.Sprintf("%s/%d", to, i)
		t := transport.NewPeerTable()
		m.endpoints = append(m.endpoints, t)
		f.listenAt(to, addr, t)
		link.Endpoints = append(link.Endpoints, path.Endpoint{
			Transport: name, Dialer: silenceable{f: f, from: from, to: addr}, Address: addr,
			Config:   transport.DialConfig{Credential: credential("new", i)},
			Previous: transport.DialConfig{Credential: credential("old", i)}, PreviousUntil: until,
		})
	}
	m.farEnd(farEnd)
	n := f.node(from)
	n.table.Links = append(n.table.Links, link)
	n.Update(n.table)
	return m
}

func (m *twoMaps) dials(endpoint int) int {
	return len(m.f.dials(m.from, fmt.Sprintf("%s/%d", m.to, endpoint)))
}

// A far end that still has the map before is reached on the preferred transport,
// and the link stays as it is, also once the far end takes the new map.
func TestAFarEndOnTheMapBeforeIsReachedAtTheSameEndpoint(t *testing.T) {
	eachDialer(t, func(t *testing.T, f *fabric, from, to string) {
		m := newTwoMaps(f, from, to, "old", time.Now().Add(24*time.Hour))
		f.waitUp(from, to)
		k := f.talk(from, to)
		k.during(time.Minute)
		dials := m.dials(0)
		m.farEnd("new")
		k.during(10 * time.Minute)
		if at, _ := f.on(from, to); at != 0 {
			t.Errorf("on endpoint %d, want 0", at)
		}
		if n := m.dials(0); n != dials || m.dials(1) != 0 {
			t.Errorf("dialed %d times more, and the next transport %d times", n-dials, m.dials(1))
		}
		if k.lost != 0 {
			t.Errorf("lost %d messages", k.lost)
		}
	})
}

// Before the credential ends, its link moves to the current one without losing
// a packet; the far end refuses the old one from then on.
func TestALinkLeavesItsPreviousCredentialBeforeItEnds(t *testing.T) {
	eachDialer(t, func(t *testing.T, f *fabric, from, to string) {
		until := time.Now().Add(10 * time.Minute)
		lossyFrom := time.Now().Add(21 * time.Minute)
		f.verdict = func(_, at string, _ int) transport.Report {
			if at == to+"/0" && time.Now().After(lossyFrom) {
				return lossy
			}
			return transport.Report{}
		}
		m := newTwoMaps(f, from, to, "old", until)
		f.waitUp(from, to)
		m.farEnd("new")
		k := f.talk(from, to)
		k.eachStep = func() {
			for _, t := range m.endpoints {
				t.DropExpired()
			}
		}
		k.during(20 * time.Minute)
		if k.lost != 0 {
			t.Errorf("lost %d messages, %v in a row", k.lost, k.gap)
		}
		if at, links := f.on(from, to); at != 0 || links != 1 {
			t.Errorf("on endpoint %d of %d links", at, links)
		}
		if links, _ := m.endpoints[0].Snapshot(); len(links) != 1 {
			t.Errorf("the far end still takes %d credentials", len(links))
		}
		if m.dials(1) != 0 {
			t.Error("dialed the next transport")
		}
		// Nor does the move end the checks of the link's health.
		dials := m.dials(0)
		k.until("replaced for its loss", 2*time.Minute, func() bool { return m.dials(0) > dials })
	})
}

// A far end that never takes the new map isn't reached past the end, whatever
// it would accept.
func TestAPreviousCredentialIsntUsedPastItsEnd(t *testing.T) {
	eachDialer(t, func(t *testing.T, f *fabric, from, to string) {
		m := newTwoMaps(f, from, to, "old", time.Now().Add(10*time.Minute))
		f.waitUp(from, to)
		pass(11 * time.Minute)
		if f.isUp(from, to) {
			t.Error("still linked past the credential's end")
		}
		m.farEnd("new")
		f.waitUp(from, to)
	})
}
