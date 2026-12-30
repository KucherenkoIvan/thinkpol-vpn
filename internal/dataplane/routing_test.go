package dataplane_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// How the router took a packet: through an egress (its name), or not.
const (
	sentDirect  = "direct"
	sentBlocked = "blocked"
)

// routeOf sends a datagram from nd to dst and reports how nd's router took
// it.
func routeOf(t *testing.T, nd *node, dst netip.Addr) string {
	t.Helper()
	before := nd.engine.Status()
	src := nd.v4
	if dst.Is6() {
		src = nd.v6
	}
	nd.stack.send(packettest.UDPDatagram(netip.AddrPortFrom(src, 4000), netip.AddrPortFrom(dst, 53), []byte("probe")))
	synctest.Wait()
	after := nd.engine.Status()
	switch {
	case after.Router.Direct > before.Router.Direct:
		return sentDirect
	case after.Router.NoRoute > before.Router.NoRoute:
		return "no route"
	case after.Router.Blocked > before.Router.Blocked:
		return sentBlocked
	}
	for _, e := range after.Egresses {
		i := slices.IndexFunc(before.Egresses, func(b router.EgressStatus) bool { return b.Name == e.Name })
		if i < 0 && e.Routed > 0 || i >= 0 && e.Routed > before.Egresses[i].Routed {
			return e.Name
		}
	}
	t.Fatalf("%s: the router never took the packet to %s", nd.name, dst)
	return ""
}

func exitOf(nd *node) string { return "exit-" + nd.id.String() }

func mustRule(t *testing.T, text string) netmap.Rule {
	t.Helper()
	r, err := netmap.ParseRule(text)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// withChain makes s the exit of device a's chain exit2, with rules.
func withChain(t *testing.T, a, s *node, ruleText ...string) {
	a.section.Chains = []netmap.Chain{{Name: "exit2", ExitNode: s.id}}
	a.section.Rules = nil
	for _, text := range ruleText {
		a.section.Rules = append(a.section.Rules, mustRule(t, text))
	}
}

// Internet traffic goes by the rules: a chain's destinations through its
// exit (on a WireGuard device of its own, so the exit's session carries
// them), direct ones nowhere in the tunnel, blocked ones nowhere at all;
// the overlay keeps working, and goes first.
func TestRulesRouteThroughTheChainsExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, b := m0()
		withChain(t, a, s,
			"local -> direct",
			"cidr:198.51.100.0/24 -> direct",
			"cidr:203.0.113.0/24 -> block",
			"cidr:2001:db8:bad::/48 -> block",
			"cidr:100.64.0.0/10 -> block", // the overlay is decided before any rule
			"default -> chain:exit2")
		for _, nd := range []*node{s, a, b} {
			nd.start(t, net)
		}
		st := a.engine.Status()
		devices := map[netmap.NodeID]string{}
		for _, p := range st.Peers {
			devices[p.ID] = p.Device
		}
		if devices[s.id] != exitOf(s) || devices[b.id] != dataplane.OverlayDevice || len(st.Egresses) != 2 {
			t.Fatalf("status %+v: the exit belongs on a device of its own", st)
		}
		if st.Rules.SplitTunnel != rules.SplitTunnelSpace || st.Rules.Direct4 == 0 || st.Rules.Direct6 == 0 || len(st.Rules.Skipped) != 0 || st.Rules.DefaultExitNodes != [2]netmap.NodeID{s.id, s.id} {
			t.Fatalf("rule status %+v", st.Rules)
		}

		ping(t, a, s.v4)
		ping(t, a, s.v6)
		ping(t, a, b.v4)
		for dst, want := range map[string]string{
			"192.0.2.80":     exitOf(s),
			"2001:db8::80":   exitOf(s),
			"198.51.100.7":   sentDirect,
			"192.168.1.1":    sentDirect,
			"fe80::1":        sentDirect,
			"203.0.113.9":    sentBlocked,
			"2001:db8:bad::": sentBlocked,
			b.v4.String():    dataplane.OverlayDevice,
			s.v4.String():    exitOf(s),
		} {
			if got := routeOf(t, a, netip.MustParseAddr(dst)); got != want {
				t.Errorf("%s: %s, want %s", dst, got, want)
			}
		}

		// The exit decrypts what a sent it for the internet (and, until
		// egress is on, drops it as not its own).
		synctest.Wait()
		if r := s.engine.Status().Router; r.NotLocal < 2 {
			t.Fatalf("server-1 never decrypted a's internet traffic: %+v", r)
		}
	})
}

// The exit's device accepts internet sources from it, but no overlay
// address other than the exit's own: an exit can't pass its packets off
// as another peer's.
func TestAnExitCannotSpeakForOtherPeers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, b := m0()
		withChain(t, a, s, "default -> chain:exit2")
		s.closedOff = true
		for _, nd := range []*node{s, a, b} {
			nd.start(t, net)
		}
		ping(t, a, s.v4) // sessions up
		for _, tc := range []struct {
			src     netip.Addr
			arrives bool
		}{
			{b.v4, false},
			{netip.MustParseAddr("100.64.0.99"), false}, // no peer's, still the overlay
			{netip.MustParseAddr("192.0.2.80"), true},
			{s.v4, true},
		} {
			src := netip.AddrPortFrom(tc.src, 53)
			dst := netip.AddrPortFrom(a.v4, 4000)
			payload := []byte("from " + tc.src.String())
			got := false
			for range 3 {
				s.stack.send(packettest.UDPDatagram(src, dst, payload))
				if receive(a, src, payload, 300*time.Millisecond) {
					got = true
					break
				}
			}
			if got != tc.arrives {
				t.Errorf("from %s via the exit: arrived %v, want %v", tc.src, got, tc.arrives)
			}
		}
	})
}

func receive(nd *node, src netip.AddrPort, payload []byte, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for {
		select {
		case p := <-nd.stack.got:
			if s, _, data, ok := packettest.UDPData(p); ok && s == src && string(data) == string(payload) {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

// blobStore is a stand-in for the store of package blobs.
type blobStore struct {
	mu    sync.Mutex
	blobs map[[32]byte][]byte
}

func (b *blobStore) get(ref netmap.BlobRef) ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	data, ok := b.blobs[ref.SHA256]
	return data, ok
}

func (b *blobStore) put(sum [32]byte, data []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.blobs[sum] = data
}

// A GeoIP list arriving after the map, the device switching presets and
// adding its own rules: each takes effect at once, without a new map; the
// list is used only once it checks out.
func TestRulesFollowListsAndLocalChoices(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b lists.Builder
		for _, p := range []string{"203.0.113.0/24", "2001:db8:77::/48"} {
			if err := b.AddPrefix(netip.MustParsePrefix(p)); err != nil {
				t.Fatal(err)
			}
		}
		set, _ := b.Build()
		blob := set.Blob()
		ref := netmap.BlobRef{Kind: netmap.BlobGeoIP, SHA256: sha256Of(blob), Size: uint64(len(blob)), Name: "dm"}
		store := &blobStore{blobs: map[[32]byte][]byte{}}

		net := memory.NewNetwork(memory.Datagram)
		a, s, _ := m0()
		withChain(t, a, s, "local -> direct", "geoip:dm -> direct", "default -> chain:exit2")
		a.section.Blobs = []netmap.BlobRef{ref}
		a.section.Presets = netmap.RulePresets{Domestic: "dm", Chain: "exit2"}
		a.blobs = store.get
		for _, nd := range []*node{s, a} {
			nd.start(t, net)
		}
		listed, unlisted := netip.MustParseAddr("203.0.113.200"), netip.MustParseAddr("8.8.8.8")
		listed6 := netip.MustParseAddr("2001:db8:77::feed:ff")
		check := func(when string, want map[netip.Addr]string, wantSkips []rules.Skip) {
			t.Helper()
			for dst, w := range want {
				if got := routeOf(t, a, dst); got != w {
					t.Errorf("%s: %s: %s, want %s", when, dst, got, w)
				}
			}
			if got := a.engine.Status().Rules.Skipped; !slices.Equal(got, wantSkips) {
				t.Errorf("%s: skipped %v, want %v", when, got, wantSkips)
			}
		}
		noList := []rules.Skip{{Origin: rules.OriginSpace, Index: 1, Reason: rules.ReasonNoList}}

		check("before the list", map[netip.Addr]string{listed: exitOf(s), unlisted: exitOf(s)}, noList)

		corrupt := slices.Clone(blob)
		corrupt[len(corrupt)-1] ^= 1
		store.put(ref.SHA256, corrupt)
		if err := a.engine.ReloadRules(); err != nil {
			t.Fatal(err)
		}
		check("with a corrupt list", map[netip.Addr]string{listed: exitOf(s)}, noList)

		store.put(ref.SHA256, blob)
		if err := a.engine.ReloadRules(); err != nil {
			t.Fatal(err)
		}
		check("with the list", map[netip.Addr]string{listed: sentDirect, listed6: sentDirect, unlisted: exitOf(s)}, nil)

		if err := a.engine.SetRules(rules.Local{SplitTunnel: rules.SplitTunnelOff}); err != nil {
			t.Fatal(err)
		}
		if st := a.engine.Status().Rules; st.SplitTunnel != rules.SplitTunnelOff || st.SplitTunnelUnavailable {
			t.Fatalf("rule status %+v", st)
		}
		check("off", map[netip.Addr]string{listed: exitOf(s), netip.MustParseAddr("192.168.0.1"): sentDirect}, nil)

		if err := a.engine.SetRules(rules.Local{
			SplitTunnel: rules.SplitTunnelDomesticDirect,
			Rules: []netmap.Rule{
				mustRule(t, "cidr:203.0.113.192/26 -> chain:exit2"),
				mustRule(t, "cidr:8.8.8.0/24 -> block"),
				mustRule(t, "domain-suffix:example.com -> direct"),
			},
		}); err != nil {
			t.Fatal(err)
		}
		check("all but domestic with local rules", map[netip.Addr]string{
			listed: exitOf(s), netip.MustParseAddr("203.0.113.1"): sentDirect, unlisted: sentBlocked,
		}, []rules.Skip{{Origin: rules.OriginLocal, Index: 2, Reason: rules.ReasonByName}})

		// The map drops the presets: the device's choice fails closed, never
		// falling back to the space's rules (which send the list direct).
		a.section.Presets = netmap.RulePresets{}
		a.apply(t)
		if st := a.engine.Status().Rules; st.SplitTunnel != rules.SplitTunnelDomesticDirect || !st.SplitTunnelUnavailable {
			t.Fatalf("rule status %+v: the preset is gone from the map", st)
		}
		check("a preset the map can't build", map[netip.Addr]string{
			listed: exitOf(s), netip.MustParseAddr("203.0.113.1"): sentBlocked, netip.MustParseAddr("1.1.1.1"): sentBlocked,
			netip.MustParseAddr("192.168.0.1"): sentDirect,
		}, []rules.Skip{{Origin: rules.OriginLocal, Index: 2, Reason: rules.ReasonByName}})
		if err := a.engine.SetRules(rules.Local{SplitTunnel: rules.SplitTunnelOff}); !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
			t.Fatalf("SetRules of an unavailable preset: %v", err)
		}
		check("everything, unavailable", map[netip.Addr]string{listed: sentBlocked, netip.MustParseAddr("10.1.1.1"): sentDirect}, nil)

		text := fmt.Sprintf("%v %+v %#v", a.engine.Status(), a.engine.Status(), a.engine.Status())
		for _, quoted := range []string{"example.com", "203.0.113.", "\"dm\"", "\"exit2\""} {
			if strings.Contains(text, quoted) {
				t.Fatalf("status quotes %q from the rules:\n%s", quoted, text)
			}
		}
	})
}

// A picked exit takes over from the usual one in the space's default rule and in
// the presets, at once and only while the map offers it; the space's other rules
// keep their chain.
func TestAPickedExitReplacesTheUsualOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, b := m0()
		withChain(t, a, s, "cidr:198.51.100.0/24 -> chain:exit2", "default -> chain:exit2")
		a.section.Chains = append(a.section.Chains, netmap.Chain{Name: "exit1", ExitNode: b.id})
		a.section.Presets = netmap.RulePresets{Chain: "exit2", Exits: []string{"exit2", "exit1"}}
		for _, nd := range []*node{s, a, b} {
			nd.start(t, net)
		}
		site, ruled := netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("198.51.100.1")
		check := func(when, wantSite, wantRuled string) {
			t.Helper()
			if got := routeOf(t, a, site); got != wantSite {
				t.Errorf("%s: a site goes %s, want %s", when, got, wantSite)
			}
			if got := routeOf(t, a, ruled); got != wantRuled {
				t.Errorf("%s: what a rule names goes %s, want %s", when, got, wantRuled)
			}
		}
		set := func(l rules.Local) {
			t.Helper()
			if err := a.engine.SetRules(l); err != nil {
				t.Fatal(err)
			}
		}
		check("the space's choice", exitOf(s), exitOf(s))
		set(rules.Local{Exit: "exit1"})
		check("exit1 picked", exitOf(b), exitOf(s))
		set(rules.Local{Exit: "exit1", SplitTunnel: rules.SplitTunnelOff})
		check("exit1 picked, everything into the tunnel", exitOf(b), exitOf(b))

		set(rules.Local{Exit: "exit1"})
		a.section.Presets.Exits = []string{"exit2"}
		a.apply(t)
		check("exit1 no longer offered", exitOf(s), exitOf(s))
		a.section.Presets.Exits = []string{"exit2", "exit1"}
		a.apply(t)
		check("exit1 offered again", exitOf(b), exitOf(s))
	})
}

// The default exits are what carries each family's background route, not
// the default rule's chain: with every address claimed for exit2 before it,
// the default rule (direct) gets nothing, and exit2's exit carries all.
func TestDefaultExitsCarryTheBackgroundRoutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, b := m0()
		withChain(t, a, s, "cidr:0.0.0.0/0 -> chain:exit2", "cidr:::/0 -> chain:exit2", "default -> direct")
		for _, nd := range []*node{s, a, b} {
			nd.start(t, net)
		}
		if got := a.engine.Status().Rules.DefaultExitNodes; got != [2]netmap.NodeID{s.id, s.id} {
			t.Fatalf("default exits %v, want exit2's exit %v for both families", got, s.id)
		}
	})
}

// A chain whose exit isn't a usable peer can't carry traffic: its
// destinations are blocked, never sent direct, and the exit stays where
// it was.
func TestAChainWithoutItsExitBlocks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, b := m0()
		withChain(t, a, s, "cidr:198.51.100.0/24 -> direct", "default -> chain:exit2")
		a.section.Chains = []netmap.Chain{{Name: "exit2", ExitNode: netmap.NodeID{9, 9, 9}}}
		for _, nd := range []*node{s, a, b} {
			nd.start(t, net)
		}
		st := a.engine.Status()
		if len(st.Egresses) != 1 || !slices.Contains(st.Rules.Skipped, rules.Skip{Origin: rules.OriginSpace, Index: 1, Reason: rules.ReasonNoChain}) || st.Rules.DefaultExitNodes != [2]netmap.NodeID{} {
			t.Fatalf("status %+v", st)
		}
		if got := routeOf(t, a, netip.MustParseAddr("192.0.2.80")); got != sentBlocked {
			t.Fatalf("internet traffic %s, want blocked", got)
		}
		if got := routeOf(t, a, netip.MustParseAddr("198.51.100.1")); got != sentDirect {
			t.Fatalf("direct traffic %s", got)
		}

		// The map fixes the chain: the exit moves to its device and carries.
		a.section.Chains[0].ExitNode = s.id
		a.apply(t)
		if got := routeOf(t, a, netip.MustParseAddr("192.0.2.80")); got != exitOf(s) {
			t.Fatalf("internet traffic %s, want %s", got, exitOf(s))
		}
		ping(t, a, s.v4)
		ping(t, a, b.v4)
	})
}

func sha256Of(b []byte) [32]byte { return sha256.Sum256(b) }

// Only a chain some rule uses gets a device for its exit: one no rule uses
// leaves its exit on the overlay device, without the internet in its
// allowed IPs. Switching rules moves the exit at once.
func TestExitDevicesFollowTheRules(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, b := m0()
		withChain(t, a, s, "local -> direct", "default -> block")
		for _, nd := range []*node{s, a, b} {
			nd.start(t, net)
		}
		device := func() string {
			for _, p := range a.engine.Status().Peers {
				if p.ID == s.id {
					return p.Device
				}
			}
			return ""
		}
		if d := device(); d != dataplane.OverlayDevice || len(a.engine.Status().Egresses) != 1 {
			t.Fatalf("an unused chain's exit is on %q, egresses %+v", d, a.engine.Status().Egresses)
		}
		if got := routeOf(t, a, netip.MustParseAddr("192.0.2.80")); got != sentBlocked {
			t.Fatalf("internet traffic %s", got)
		}

		if err := a.engine.SetRules(rules.Local{Rules: []netmap.Rule{mustRule(t, "cidr:192.0.2.0/24 -> chain:exit2")}}); err != nil {
			t.Fatal(err)
		}
		if d := device(); d != exitOf(s) {
			t.Fatalf("the exit is on %q once a rule uses its chain", d)
		}
		if got := routeOf(t, a, netip.MustParseAddr("192.0.2.80")); got != exitOf(s) {
			t.Fatalf("internet traffic %s", got)
		}
		ping(t, a, s.v4)

		if err := a.engine.SetRules(rules.Local{}); err != nil {
			t.Fatal(err)
		}
		if d := device(); d != dataplane.OverlayDevice || len(a.engine.Status().Egresses) != 1 {
			t.Fatalf("the exit is on %q after its chain went out of use", d)
		}
		ping(t, a, s.v4)
		ping(t, a, b.v4)
	})
}

// The map moves dm to a new list the node doesn't have yet: the rules keep
// the previous one (EngineConfig.StandIn) until the new one checks out.
func TestRulesKeepThePreviousListUntilItsSuccessorArrives(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		list := func(prefixes ...string) ([]byte, netmap.BlobRef) {
			var b lists.Builder
			for _, p := range prefixes {
				if err := b.AddPrefix(netip.MustParsePrefix(p)); err != nil {
					t.Fatal(err)
				}
			}
			set, _ := b.Build()
			blob := set.Blob()
			return blob, netmap.BlobRef{Kind: netmap.BlobGeoIP, SHA256: sha256Of(blob), Size: uint64(len(blob)), Name: "dm"}
		}
		old, oldRef := list("203.0.113.0/24")
		next, nextRef := list("192.0.2.0/24")
		store := &blobStore{blobs: map[[32]byte][]byte{}}
		var standIns atomic.Int32
		net := memory.NewNetwork(memory.Datagram)
		a, s, _ := m0()
		withChain(t, a, s, "geoip:dm -> direct", "default -> chain:exit2")
		a.section.Blobs = []netmap.BlobRef{nextRef}
		a.blobs = store.get
		a.standIn = func(kind netmap.BlobKind, name string) (netmap.BlobRef, []byte, bool) {
			standIns.Add(1)
			if kind == netmap.BlobGeoIP && name == "dm" {
				return oldRef, old, true
			}
			return netmap.BlobRef{}, nil, false
		}
		for _, nd := range []*node{s, a} {
			nd.start(t, net)
		}
		listed, newer := netip.MustParseAddr("203.0.113.200"), netip.MustParseAddr("192.0.2.5")
		if got := routeOf(t, a, listed); got != sentDirect {
			t.Errorf("with the previous list standing in: %s goes %s", listed, got)
		}
		if standIns.Load() == 0 {
			t.Fatal("the stand-in was never asked")
		}
		store.put(nextRef.SHA256, next)
		if err := a.engine.ReloadRules(); err != nil {
			t.Fatal(err)
		}
		if got := routeOf(t, a, newer); got != sentDirect {
			t.Errorf("with the new list: %s goes %s", newer, got)
		}
		if got := routeOf(t, a, listed); got != exitOf(s) {
			t.Errorf("with the new list: %s goes %s, want the exit", listed, got)
		}
	})
}
