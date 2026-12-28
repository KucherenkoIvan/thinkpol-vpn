//go:build linux && !android

package supervisor

import (
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/gate"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

func idleGateHost(t *testing.T) *gateHost {
	t.Helper()
	reg, err := transport.NewRegistry(udp.New(udp.Options{}), reality.New(reality.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	return &gateHost{opts: Options{Transports: reg}, relisted: make(chan struct{}, 1), heard: make(chan struct{}, 1)}
}

// A listener that stays keeps its id, by which its worker keeps the connections it has
// from it; one whose settings changed is another. The same list starts no new gate.
func TestAListenerKeepsItsID(t *testing.T) {
	g := idleGateHost(t)
	ids := func() (ids []uint32) {
		for _, l := range g.listeners {
			ids = append(ids, l.id)
		}
		return ids
	}
	a, b := Listener{Transport: udp.Name, Address: "192.0.2.1:1"}, Listener{Transport: reality.Name, Address: "192.0.2.1:2", Settings: []byte("one")}
	g.setListeners([]Listener{a, b})
	if !g.stale || !g.renew() {
		t.Fatal("a first list has no gate started")
	}
	g.setListeners([]Listener{a, b})
	if g.stale || len(g.relisted) != 0 {
		t.Fatal("the same list has a new gate started")
	}
	b.Settings = []byte("two")
	g.setListeners([]Listener{b, a})
	if got := ids(); !g.stale || got[0] != 3 || got[1] != 1 {
		t.Fatalf("ids %v after the settings of the second changed, want 3 and 1", got)
	}
	g.setListeners(nil)
	if g.renew() {
		t.Fatal("a gate for no listeners")
	}
}

// A stream listener's settings, reality's private key among them, go only to spaces with
// links of its transport.
func TestAStreamListenersSettingsGoOnlyToSpacesWithItsLinks(t *testing.T) {
	g := idleGateHost(t)
	g.setListeners([]Listener{{Transport: reality.Name, Address: "192.0.2.1:443", Settings: []byte("key")}, {Transport: udp.Name, Address: "192.0.2.1:443", Settings: []byte("udp's")}})
	with, without := transport.SpaceID{1}, transport.SpaceID{2}
	g.links = []gate.SpaceLinks{
		{Space: with, Links: map[string][]transport.PeerLink{reality.Name: {{}}}},
		{Space: without, Links: map[string][]transport.PeerLink{udp.Name: {{}}}},
	}
	if ls := g.workerListeners(with); len(ls) != 2 || string(ls[0].Settings) != "key" || ls[1].Settings != nil {
		t.Errorf("a space with its links is told %+v", ls)
	}
	if ls := g.workerListeners(without); len(ls) != 1 || ls[0].Transport != udp.Name {
		t.Errorf("a space without its links is told %+v", ls)
	}
}

// A gate that is taken over has the secrets of its listeners' transports and no others.
func TestTheGateGetsOnlyItsListenersTransportsLinks(t *testing.T) {
	g := idleGateHost(t)
	g.setListeners([]Listener{{Transport: udp.Name, Address: "192.0.2.1:443"}})
	all := map[string][]transport.PeerLink{udp.Name: {{Verifier: []byte("udp's")}}, reality.Name: {{Verifier: []byte("reality's")}}}
	g.setLinks(map[transport.SpaceID]map[string][]transport.PeerLink{{1}: all})
	told := g.linksToListeners()
	if len(told) != 1 || len(told[0].Links) != 1 || len(told[0].Links[udp.Name]) != 1 {
		t.Errorf("told %+v", told)
	}
	g.setListeners([]Listener{{Transport: reality.Name, Address: "192.0.2.1:443"}})
	if told := g.linksToListeners(); len(told[0].Links[reality.Name]) != 1 || len(told[0].Links) != 1 {
		t.Errorf("with a reality listener told %+v", told)
	}
}
