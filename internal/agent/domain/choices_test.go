package domain_test

import (
	"errors"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Each choice is the member's, else the owner's, else the built-in one, on its own; a
// member's "off" stands over the owner's "on", and an empty list is a choice.
func TestAChoiceFallsBackToTheOwnersThenTheBuiltIn(t *testing.T) {
	list := []netmap.Rule{{Action: netmap.Direct}}
	owner := domain.Choices{ConnectOnBoot: new(true), Mode: new(domain.ModeLAN), SplitTunnel: new(rules.SplitTunnelOff), Exit: new("nl"), AddressRules: &list, Apps: &[]string{"org.example.a"},
		KillSwitch: new(true), AllowLocalNetwork: new(true)}
	owners := domain.Settings{ConnectOnBoot: true, Mode: domain.ModeLAN, Rules: rules.Local{SplitTunnel: rules.SplitTunnelOff, Exit: "nl", Rules: list, Apps: []string{"org.example.a"}}, KillSwitch: true, AllowLocalNetwork: true}
	but := func(change func(*domain.Settings)) domain.Settings {
		s := owners
		change(&s)
		return s
	}
	picked := domain.TransportChoices{{1}: {Off: true}}
	for name, tc := range map[string]struct {
		member, owner domain.Choices
		want          domain.Settings
	}{
		"nothing chosen":                 {domain.Choices{}, domain.Choices{}, domain.Settings{Mode: domain.ModeTunnel}},
		"the owner's":                    {domain.Choices{}, owner, owners},
		"the member's over the built-in": {owner, domain.Choices{}, owners},
		"the member's over the owner's": {domain.Choices{ConnectOnBoot: new(false), Mode: new(domain.ModeTunnel), SplitTunnel: new(rules.SplitTunnelSpace), Exit: new(""), AddressRules: new([]netmap.Rule(nil)), Apps: new([]string(nil)),
			KillSwitch: new(false), AllowLocalNetwork: new(false)}, owner, domain.Settings{Mode: domain.ModeTunnel}},
		"one of each":          {domain.Choices{KillSwitch: new(false)}, owner, but(func(s *domain.Settings) { s.KillSwitch = false })},
		"transports":           {domain.Choices{Transports: picked}, owner, but(func(s *domain.Settings) { s.Transports = picked })},
		"a join to the tunnel": {domain.JoinRequest{LAN: true, Tunnel: true}.Choices(domain.Choices{}, true), owner, but(func(s *domain.Settings) { s.Mode, s.KillSwitch = domain.ModeTunnel, false })},
		"a join, kill switch":  {domain.JoinRequest{Tunnel: true, KillSwitch: true}.Choices(domain.Choices{}, true), domain.Choices{}, domain.Settings{Mode: domain.ModeTunnel, KillSwitch: true}},
		"a join anew": {domain.JoinRequest{LAN: true, ConnectOnBoot: new(true), AllowLocalNetwork: new(false)}.Choices(domain.Choices{}, true), domain.Choices{AllowLocalNetwork: new(true)},
			domain.Settings{Mode: domain.ModeLAN, ConnectOnBoot: true}},
		"a join without tunnel": {domain.JoinRequest{LAN: true, KillSwitch: true}.Choices(domain.Choices{}, true), domain.Choices{}, domain.Settings{Mode: domain.ModeLAN}},
	} {
		got := domain.Settle(tc.member, tc.owner, domain.Choices{})
		got.Links, got.Sources = nil, nil
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

// The space's default stands where neither the member nor config.json says, and the settings
// say whose each one is.
func TestTheSpacesDefaultComesLast(t *testing.T) {
	upstream, minute := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}, &netmap.IdleCheck{Min: time.Minute, Max: time.Minute}
	var s netmap.Section
	s.Node.Defaults = netmap.Defaults{KillSwitch: new(true), AllowLocalNetwork: new(true), ConnectOnBoot: new(true), SplitTunnel: netmap.SplitTunnelOff, DNSUpstreams: upstream, Apps: []string{"org.example.a"},
		RedialInterval: new(time.Second), SuspendIdleLinks: new(true), Links: map[string]netmap.LinkTiming{"udp": {WakeupLimit: new(8 * time.Second), IdleCheck: minute}, "reality": {IdleCheck: minute}}}
	space := domain.SpaceChoices(s)

	got := domain.Settle(domain.Choices{}, domain.Choices{}, space)
	if !got.KillSwitch || !got.AllowLocalNetwork || !got.ConnectOnBoot || got.Rules.SplitTunnel != rules.SplitTunnelOff || !slices.Equal(got.Rules.Apps, s.Node.Defaults.Apps) || !slices.Equal(got.DNSUpstreams, upstream) ||
		got.RedialInterval != time.Second || !got.SuspendIdleLinks || !reflect.DeepEqual(got.Links, s.Node.Defaults.Links) {
		t.Errorf("nobody chose: %+v", got)
	}

	fives := &netmap.IdleCheck{Min: 5 * time.Second, Max: 5 * time.Second}
	got = domain.Settle(domain.Choices{KillSwitch: new(false), Exit: new("nl")},
		domain.Choices{KillSwitch: new(true), AllowLocalNetwork: new(false), DNSUpstreams: new([]netip.AddrPort(nil)), Links: map[string]netmap.LinkTiming{"udp": {IdleCheck: fives}}}, space)
	if got.KillSwitch || got.AllowLocalNetwork || got.DNSUpstreams != nil || got.Links["udp"].IdleCheck != fives || *got.Links["udp"].WakeupLimit != 8*time.Second {
		t.Errorf("the space's went over the member's or config.json's: %+v", got)
	}
	want := map[string]domain.Source{
		"kill_switch": domain.FromMember, "exit": domain.FromMember, "allow_local_network": domain.FromConfig, "dns.upstream": domain.FromConfig,
		"connect_on_boot": domain.FromSpace, "split_tunnel": domain.FromSpace, "apps": domain.FromSpace, "link_redial_interval_ms": domain.FromSpace, "suspend_idle_links": domain.FromSpace, "mode": domain.BuiltIn, "routing_rules": domain.BuiltIn,
		"transports.udp.idle_check": domain.FromConfig, "transports.udp.wakeup_limit_seconds": domain.FromSpace, "transports.reality.idle_check": domain.FromSpace,
	}
	if !maps.Equal(got.Sources, want) {
		t.Errorf("sources %v, want %v", got.Sources, want)
	}
	if s.Node.Defaults.Links["udp"].IdleCheck != minute {
		t.Error("settling changed the section")
	}
}

func TestAPickIsCheckedAgainstTheMap(t *testing.T) {
	first, second, device := netmap.NodeID{1}, netmap.NodeID{2}, netmap.NodeID{3}
	udp, xhttp := netmap.Endpoint{Transport: "udp"}, netmap.Endpoint{Transport: "xhttp", FallbackOnly: true}
	noExit := netmap.Section{
		Links: []netmap.Link{{Peer: first, Endpoints: []netmap.Endpoint{udp, xhttp}}, {Peer: second, Endpoints: []netmap.Endpoint{udp}}, {Peer: device, Endpoints: []netmap.Endpoint{udp}}},
		Peers: []netmap.Peer{{ID: device, Sleeps: true}},
	}
	exits := noExit
	exits.Rules, exits.Presets.Exits = []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.ToChain("nl")}}, []string{"nl"}
	off, automatic := domain.TransportChoice{Off: true}, domain.TransportChoice{}
	pick := func(c domain.TransportChoices, entry netmap.NodeID, choice domain.TransportChoice) func() (domain.Choices, bool, error) {
		return func() (domain.Choices, bool, error) { return c.PickTransports(noExit, entry, choice) }
	}
	other := func(c domain.Choices, err error) func() (domain.Choices, bool, error) {
		return func() (domain.Choices, bool, error) { return c, false, err }
	}
	for name, tc := range map[string]struct {
		pick func() (domain.Choices, bool, error)
		want domain.Choices
		last bool
		err  error
	}{
		"the tunnel":            {other(domain.PickMode(exits, domain.ModeTunnel)), domain.Choices{Mode: new(domain.ModeTunnel)}, false, nil},
		"the tunnel, no exit":   {other(domain.PickMode(noExit, domain.ModeTunnel)), domain.Choices{}, false, domain.ErrNoExit},
		"lan, no exit":          {other(domain.PickMode(noExit, domain.ModeLAN)), domain.Choices{Mode: new(domain.ModeLAN)}, false, nil},
		"no mode there is":      {other(domain.PickMode(exits, "vpn")), domain.Choices{}, false, domain.ErrUnknownMode},
		"an exit":               {other(domain.PickExit(exits, "nl")), domain.Choices{Exit: new("nl")}, false, nil},
		"the space's exit":      {other(domain.PickExit(noExit, "")), domain.Choices{Exit: new("")}, false, nil},
		"another exit":          {other(domain.PickExit(exits, "us")), domain.Choices{}, false, domain.ErrUnknownExit},
		"transports":            {pick(nil, first, domain.TransportChoice{Order: []string{"udp", "udp"}}), domain.Choices{Transports: domain.TransportChoices{first: {Order: []string{"udp"}}}}, false, nil},
		"another transport":     {pick(nil, first, domain.TransportChoice{Order: []string{"reality"}}), domain.Choices{}, false, domain.ErrUnknownTransport},
		"a fallback":            {pick(nil, first, domain.TransportChoice{Order: []string{"xhttp"}}), domain.Choices{}, false, domain.ErrFallbackOnly},
		"another node":          {pick(nil, netmap.NodeID{9}, off), domain.Choices{}, false, domain.ErrUnknownNode},
		"a member's device":     {pick(nil, device, off), domain.Choices{}, false, domain.ErrUnknownNode},
		"one off":               {pick(nil, first, off), domain.Choices{Transports: domain.TransportChoices{first: off}}, false, nil},
		"the other off too":     {pick(domain.TransportChoices{first: off}, second, off), domain.Choices{Transports: domain.TransportChoices{second: off}}, true, nil},
		"off, not in force yet": {pick(domain.TransportChoices{first: off, second: off}, second, off), domain.Choices{Transports: domain.TransportChoices{first: automatic, second: off}}, false, nil},
	} {
		got, last, err := tc.pick()
		if !reflect.DeepEqual(got, tc.want) || last != tc.last || !errors.Is(err, tc.err) {
			t.Errorf("%s: %+v, the last %v, %v; want %+v, %v, %v", name, got, last, err, tc.want, tc.last, tc.err)
		}
	}
}
