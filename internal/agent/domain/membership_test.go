package domain_test

import (
	"crypto/ed25519"
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type space struct {
	signing ed25519.PrivateKey
	id      netmap.SpaceID
	node    netmap.NodeID
	key     netmap.NodePrivateKey
}

func newSpace() space {
	_, signing, _ := ed25519.GenerateKey(nil)
	return space{signing: signing, id: netmap.NewSpaceID(), node: netmap.NodeID{1}, key: netmap.GenerateNodeKey()}
}

// Maps of the test space, by what they ask of the node.
const (
	uses    = "uses the space"
	serves  = "serves"
	without = "has no section"
)

func (s space) build(t *testing.T, version uint64, asks string) []byte {
	t.Helper()
	key, node := s.key.Public(), netmap.NodeSettings{ID: s.node, IPv4: netip.MustParseAddr("100.64.0.1"), IPv4Network: netip.MustParsePrefix("100.64.0.0/10"),
		IPv6: netip.MustParseAddr("fd00:1:2::1"), IPv6Network: netip.MustParsePrefix("fd00:1:2::/48")}
	switch asks {
	case uses:
		node.Switches = netmap.Switches{LAN: true, Tunnel: true}
	case serves:
		node.Switches = netmap.Switches{Relay: true}
	case without:
		key = netmap.GenerateNodeKey().Public()
	}
	b, err := netmap.Build(s.signing, netmap.Contents{SpaceID: s.id, Version: version, RecoveryKey: make([]byte, ed25519.PublicKeySize), Recipients: []netmap.Recipient{{Key: key, Section: netmap.Section{Node: node}}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (s space) membership(t *testing.T, asks string, closedOff bool) *domain.Membership {
	t.Helper()
	m, err := netmap.Verify(s.build(t, 1, asks), netmap.Trust{SpaceID: s.id, SigningKey: s.signing.Public().(ed25519.PublicKey)})
	if err != nil {
		t.Fatal(err)
	}
	member, err := domain.NewMembership(m, s.key, s.node, closedOff, func(sec netmap.Section) (netmap.Section, []domain.Rejected) {
		asked := sec.Node.Tunnel
		sec.Node.Tunnel = false
		if asked {
			return sec, []domain.Rejected{{What: "tunnel", Why: domain.SwitchNotAllowed}}
		}
		return sec, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return member
}

// What each newer map makes of a member's machine and of a node that runs closed off:
// what it runs, what is told once, and whether the machine's network is left alone.
func TestWhatANewerMapMakesOfTheNode(t *testing.T) {
	const rejected, gone, back, began, ended = domain.PartsRejected, domain.RemovedFromSpace, domain.BackInSpace, domain.MismatchBegan, domain.MismatchEnded
	type step struct {
		asks       string
		out        bool
		leavesHost bool
		told       []domain.Event
	}
	for name, tc := range map[string]struct {
		closedOff bool
		steps     []step
	}{
		"a member's machine, runs, asked to serve, runs": {false, []step{
			{uses, false, false, []domain.Event{rejected}}, {serves, true, false, []domain.Event{began}}, {serves, true, false, nil},
			{uses, false, false, []domain.Event{ended, rejected}}}},
		"a member's machine, removed, still, asked to serve, back": {false, []step{
			{without, true, false, []domain.Event{gone}}, {without, true, false, nil}, {serves, true, false, []domain.Event{back, began}},
			{uses, false, false, []domain.Event{ended, rejected}}}},
		"a member's machine started on a map that asks it to serve, removed, asked again": {false, []step{
			{serves, true, true, []domain.Event{began}}, {serves, true, true, nil}, {without, true, false, []domain.Event{gone}},
			{serves, true, false, []domain.Event{back, began}}}},
		"a closed off node asked for a device": {true, []step{
			{uses, true, false, []domain.Event{began}}, {serves, false, false, []domain.Event{ended}}, {without, true, false, []domain.Event{gone}},
			{serves, false, false, []domain.Event{back}}}},
	} {
		s := newSpace()
		m := s.membership(t, tc.steps[0].asks, tc.closedOff)
		for i, want := range tc.steps {
			version := uint64(i + 1)
			if i > 0 {
				if err := m.TakeMap(s.build(t, version, want.asks)); err != nil {
					t.Fatalf("%s, map %d: %v", name, version, err)
				}
			}
			told := m.PopEvents()
			if m.Out() != want.out || m.KeepsHostAsFound() != want.leavesHost || !slices.Equal(told, want.told) || m.Map().Header().Version != version {
				t.Errorf("%s, map %d: out %v, leaves the host %v, told %v, on version %d; want %+v", name, version, m.Out(), m.KeepsHostAsFound(), told, m.Map().Header().Version, want)
			}
			if m.Removed() != (want.asks == without) || m.Mismatch() != (want.out && want.asks != without) {
				t.Errorf("%s, map %d: removed %v, mismatch %v", name, version, m.Removed(), m.Mismatch())
			}
			if runs := m.InUse().Node.ID == s.node; runs == want.out || (len(m.Rejected()) > 0) != (!want.out && want.asks == uses) || m.Section().Node.Tunnel {
				t.Errorf("%s, map %d: runs %v, rejected %v, section %+v", name, version, runs, m.Rejected(), m.Section().Node)
			}
		}
	}
}

// Removed, a node keeps its last section, and no older map brings it back.
func TestAnOlderMapChangesNothing(t *testing.T) {
	s := newSpace()
	m := s.membership(t, uses, false)
	if err := m.TakeMap(s.build(t, 3, without)); err != nil {
		t.Fatal(err)
	}
	m.PopEvents()
	other := s
	other.id = netmap.NewSpaceID()
	for name, b := range map[string][]byte{"older": s.build(t, 2, uses), "the same version": s.build(t, 3, uses), "another space's": other.build(t, 4, uses), "none": []byte("no map")} {
		err := m.TakeMap(b)
		if older := name == "older" || name == "the same version"; err == nil || errors.Is(err, domain.ErrMapNotNewer) != older {
			t.Errorf("%s: %v", name, err)
		}
		if !m.Removed() || m.Map().Header().Version != 3 || m.Section().Node.ID != s.node || len(m.PopEvents()) != 0 {
			t.Errorf("%s changed what the node runs: version %d, removed %v", name, m.Map().Header().Version, m.Removed())
		}
	}
}

func TestASectionOfAnotherNodeIsRefused(t *testing.T) {
	s := newSpace()
	m := s.membership(t, uses, false)
	other := s
	other.node = netmap.NodeID{2}
	var refused *domain.OtherNodesSectionError
	if err := m.TakeMap(other.build(t, 2, uses)); !errors.As(err, &refused) || m.Map().Header().Version != 1 || m.Out() {
		t.Errorf("%v, on version %d, out %v", err, m.Map().Header().Version, m.Out())
	}
}

func TestWhatANodeRunsAsItRuns(t *testing.T) {
	for name, tc := range map[string]struct {
		node               netmap.NodeSettings
		member, closedOffs bool
	}{
		"nothing":                   {netmap.NodeSettings{}, true, true},
		"lan":                       {netmap.NodeSettings{Switches: netmap.Switches{LAN: true}}, true, false},
		"tunnel":                    {netmap.NodeSettings{Switches: netmap.Switches{Tunnel: true}}, true, false},
		"relay":                     {netmap.NodeSettings{Switches: netmap.Switches{Relay: true}}, false, true},
		"egress":                    {netmap.NodeSettings{Switches: netmap.Switches{Egress: true}}, false, true},
		"listeners":                 {netmap.NodeSettings{Listeners: []netmap.Listener{{Transport: "udp"}}}, false, true},
		"tunnel, ingress and relay": {netmap.NodeSettings{Switches: netmap.Switches{Tunnel: true, Ingress: true, Relay: true}}, true, false},
		"lan and egress":            {netmap.NodeSettings{Switches: netmap.Switches{LAN: true, Egress: true}}, true, false},
		"tunnel and egress":         {netmap.NodeSettings{Switches: netmap.Switches{Tunnel: true, Egress: true}}, true, false},
		"lan and listeners":         {netmap.NodeSettings{Switches: netmap.Switches{LAN: true}, Listeners: []netmap.Listener{{Transport: "udp"}}}, true, false},
	} {
		s := netmap.Section{Node: tc.node}
		if a, b := domain.Fits(false, s), domain.Fits(true, s); a != tc.member || b != tc.closedOffs {
			t.Errorf("%s: a member's machine runs it %v, a closed off node %v", name, a, b)
		}
	}
}

// A map the space signed is no use to a machine it has no section for, nor to one it takes
// for another.
func TestAMapIsOpenedForItsNodeAlone(t *testing.T) {
	s := newSpace()
	b, trust := s.build(t, 1, uses), netmap.Trust{SpaceID: s.id, SigningKey: s.signing.Public().(ed25519.PublicKey)}
	foreign := trust
	foreign.SpaceID = netmap.NewSpaceID()
	var others *domain.OtherNodesSectionError
	if m, sec, err := domain.OpenMap(b, trust, s.key, s.node); err != nil || m == nil || sec.Node.ID != s.node {
		t.Errorf("its own: %v", err)
	}
	if m, _, err := domain.OpenMap(b, trust, netmap.GenerateNodeKey(), s.node); !errors.Is(err, netmap.ErrNotRecipient) || m == nil {
		t.Errorf("no section: %v", err)
	}
	if _, _, err := domain.OpenMap(b, trust, s.key, netmap.NodeID{2}); !errors.As(err, &others) {
		t.Errorf("another node's: %v", err)
	}
	if m, _, err := domain.OpenMap(b, foreign, s.key, s.node); err == nil || m != nil {
		t.Errorf("another space's: %v", err)
	}
}
