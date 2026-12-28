package domain_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Each transport and switch config.json doesn't list goes, named, and nothing else
// of the section does.
func TestASectionIsNarrowedToWhatTheConfigAllows(t *testing.T) {
	named, unnamed := netmap.NodeID{1}, netmap.NodeID{2}
	udp, reality := netmap.Endpoint{Transport: "udp", LinkMTU: 1}, netmap.Endpoint{Transport: "reality", LinkMTU: 2}
	asked := func() netmap.Section {
		return netmap.Section{
			Node: netmap.NodeSettings{Switches: netmap.Switches{Ingress: true, Relay: true, Egress: true},
				// Two of udp's, as on a dual-stack server.
				Listeners: []netmap.Listener{{Transport: "udp", Settings: []byte{4}}, {Transport: "reality"}, {Transport: "udp", Settings: []byte{6}}}},
			Peers: []netmap.Peer{{ID: named, Name: "relay-1"}, {ID: unnamed}},
			Links: []netmap.Link{
				{Peer: named, Endpoints: []netmap.Endpoint{udp, reality}},
				{Peer: unnamed, Endpoints: []netmap.Endpoint{udp}},
			},
			Inbound: []netmap.InboundLink{{Peer: named, Transport: "udp"}, {Peer: unnamed, Transport: "p2p"}},
			Routes:  []netmap.Route{{Destination: unnamed, NextHops: []netmap.NodeID{named}}},
			Chains:  []netmap.Chain{{Name: "out"}},
		}
	}
	all := func() domain.Allowed {
		return domain.Allowed{Transports: []string{"p2p", "reality", "udp"}, Ingress: true, Relay: true, Egress: true}
	}
	for _, tc := range []struct {
		name  string
		allow func(*domain.Allowed)
		want  func(*netmap.Section)
		left  []domain.Rejected
	}{
		{"everything", func(*domain.Allowed) {}, func(*netmap.Section) {}, nil},
		{"no ingress", func(a *domain.Allowed) { a.Ingress = false }, func(s *netmap.Section) { s.Node.Ingress = false },
			[]domain.Rejected{{What: "ingress", Why: domain.SwitchNotAllowed}}},
		{"no relay", func(a *domain.Allowed) { a.Relay = false }, func(s *netmap.Section) { s.Node.Relay, s.Routes = false, nil },
			[]domain.Rejected{{What: "relay", Why: domain.SwitchNotAllowed}}},
		{"no egress", func(a *domain.Allowed) { a.Egress = false }, func(s *netmap.Section) { s.Node.Egress = false },
			[]domain.Rejected{{What: "egress", Why: domain.SwitchNotAllowed}}},
		{"no udp", func(a *domain.Allowed) { a.Transports = []string{"p2p", "reality"} }, func(s *netmap.Section) {
			s.Links[0].Endpoints, s.Links[1].Endpoints = []netmap.Endpoint{reality}, []netmap.Endpoint{}
			s.Node.Listeners = s.Node.Listeners[1:2]
		}, []domain.Rejected{{What: "link to relay-1 over udp", Why: domain.TransportNotAllowed}, {What: "link to " + unnamed.String() + " over udp", Why: domain.TransportNotAllowed},
			{What: "udp listener", Why: domain.TransportNotAllowed}}},
		{"no reality", func(a *domain.Allowed) { a.Transports = []string{"p2p", "udp"} }, func(s *netmap.Section) {
			s.Links[0].Endpoints = []netmap.Endpoint{udp}
			s.Node.Listeners = []netmap.Listener{s.Node.Listeners[0], s.Node.Listeners[2]}
		}, []domain.Rejected{{What: "link to relay-1 over reality", Why: domain.TransportNotAllowed}, {What: "reality listener", Why: domain.TransportNotAllowed}}},
		{"no p2p", func(a *domain.Allowed) { a.Transports = []string{"reality", "udp"} }, func(s *netmap.Section) { s.Inbound = s.Inbound[:1] },
			[]domain.Rejected{{What: "links in over p2p", Why: domain.TransportNotAllowed}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			allowed, given, want := all(), asked(), asked()
			tc.allow(&allowed)
			tc.want(&want)
			got, left := allowed.Narrow(given, p2pAlone)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got  %+v\nwant %+v", got, want)
			}
			if !slices.Equal(left, tc.left) {
				t.Errorf("rejected %v, want %v", left, tc.left)
			}
			if !reflect.DeepEqual(given, asked()) {
				t.Errorf("the section given was changed: %+v", given)
			}
		})
	}
}

// Links between two that talk come in without ingress. Through them a member's machine that
// refused ingress would relay all the same.
func TestAMembersMachineThatRefusesIngressRelaysNothing(t *testing.T) {
	refused := func(what ...string) (out []domain.Rejected) {
		for _, w := range what {
			out = append(out, domain.Rejected{What: w, Why: domain.SwitchNotAllowed})
		}
		return out
	}
	for name, tc := range map[string]struct {
		asked   netmap.Switches
		allowed domain.Allowed
		relays  bool
		left    []domain.Rejected
	}{
		"both allowed":                      {netmap.Switches{LAN: true, Ingress: true, Relay: true}, domain.Allowed{Ingress: true, Relay: true}, true, nil},
		"relay alone allowed":               {netmap.Switches{LAN: true, Ingress: true, Relay: true}, domain.Allowed{Relay: true}, false, refused("ingress", "relay")},
		"ingress alone allowed":             {netmap.Switches{LAN: true, Ingress: true, Relay: true}, domain.Allowed{Ingress: true}, false, refused("relay")},
		"none":                              {netmap.Switches{Tunnel: true, Ingress: true, Relay: true}, domain.Allowed{}, false, refused("ingress", "relay")},
		"relay alone allowed and asked for": {netmap.Switches{LAN: true, Relay: true}, domain.Allowed{Relay: true}, false, refused("relay")},
	} {
		s := netmap.Section{Routes: []netmap.Route{{Destination: netmap.NodeID{2}}}}
		s.Node.Switches = tc.asked
		got, left := tc.allowed.Narrow(s, p2pAlone)
		if got.Node.Relay != tc.relays || len(got.Routes) > 0 != tc.relays || !slices.Equal(left, tc.left) {
			t.Errorf("%s: relays %v by %v, rejected %v", name, got.Node.Relay, got.Routes, left)
		}
	}
}

// A switch the map doesn't give isn't reported as refused.
func TestNothingIsLeftOutOfAMapThatAsksForLess(t *testing.T) {
	asked := netmap.Section{Links: []netmap.Link{{Endpoints: []netmap.Endpoint{{Transport: "udp"}}}}}
	if _, left := (domain.Allowed{Transports: []string{"udp"}}).Narrow(asked, p2pAlone); left != nil {
		t.Errorf("rejected %v", left)
	}
}

// A default the node can't use costs itself alone, and is named.
func TestADefaultTheNodeCantUseIsLeftOut(t *testing.T) {
	limit, tooLong := 8*time.Second, linksettings.MaxWakeupLimit+time.Second
	var asked netmap.Section
	asked.Node.Defaults = netmap.Defaults{KillSwitch: new(true), SplitTunnel: "sideways", Links: map[string]netmap.LinkTiming{
		"udp":     {WakeupLimit: &limit, IdleCheck: &netmap.IdleCheck{Min: 2 * time.Second, Max: time.Second}},
		"reality": {WakeupLimit: &tooLong},
		"p2p":     {WakeupLimit: &limit},
	}}
	got, left := domain.Allowed{Transports: []string{"reality", "udp"}}.Narrow(asked, p2pAlone)
	if want := (netmap.Defaults{KillSwitch: new(true), Links: map[string]netmap.LinkTiming{"udp": {WakeupLimit: &limit}, "reality": {}}}); !reflect.DeepEqual(got.Node.Defaults, want) {
		t.Errorf("got %+v, want %+v", got.Node.Defaults, want)
	}
	if want := []domain.Rejected{
		{What: "split_tunnel", Why: domain.DefaultNotUsable}, {What: "transports.reality.wakeup_limit_seconds", Why: domain.DefaultNotUsable},
		{What: "transports.udp.idle_check", Why: domain.DefaultNotUsable}, {What: "transports.p2p", Why: domain.TransportNotAllowed},
	}; !slices.Equal(left, want) {
		t.Errorf("rejected %v, want %v", left, want)
	}
	if len(asked.Node.Defaults.Links) != 3 {
		t.Error("the section given was changed")
	}
}

func p2pAlone(transport string) bool { return transport == "p2p" }

// A machine that is dialed is asked for the space's map and lists, whatever the
// transport; one that lets nobody in isn't.
func TestWhoIsAskedForTheMap(t *testing.T) {
	listens := []netmap.Listener{{Transport: "udp"}}
	for name, tc := range map[string]struct {
		s    netmap.Section
		want bool
	}{
		"a public port":                     {netmap.Section{Node: netmap.NodeSettings{Switches: netmap.Switches{LAN: true, Ingress: true}, Listeners: listens}}, true},
		"a public port, ingress turned off": {netmap.Section{Node: netmap.NodeSettings{Switches: netmap.Switches{LAN: true}, Listeners: listens}}, false},
		"a p2p link in":                     {netmap.Section{Inbound: []netmap.InboundLink{{Transport: "p2p"}}}, true},
		"links out alone":                   {netmap.Section{Links: []netmap.Link{{}}}, false},
	} {
		if got := domain.AnswersNeighbors(tc.s); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
