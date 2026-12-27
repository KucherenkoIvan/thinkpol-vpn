package domain_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Each choice is the member's, else the owner's, else the built-in one, on its own; a
// member's "off" stands over the owner's "on", and an empty list is a choice.
func TestAChoiceFallsBackToTheOwnersThenTheBuiltIn(t *testing.T) {
	list := []netmap.Rule{{Action: netmap.Direct}}
	owner := domain.Choices{ConnectOnBoot: new(true), Mode: new(domain.ModeLAN), SplitTunnel: new(rules.SplitTunnelOff), Exit: new("nl"), AddressRules: &list,
		KillSwitch: new(true), AllowLocalNetwork: new(true)}
	owners := domain.Settings{ConnectOnBoot: true, Mode: domain.ModeLAN, Rules: rules.Local{SplitTunnel: rules.SplitTunnelOff, Exit: "nl", Rules: list}, KillSwitch: true, AllowLocalNetwork: true}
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
		"the member's over the owner's": {domain.Choices{ConnectOnBoot: new(false), Mode: new(domain.ModeTunnel), SplitTunnel: new(rules.SplitTunnelSpace), Exit: new(""), AddressRules: new([]netmap.Rule(nil)),
			KillSwitch: new(false), AllowLocalNetwork: new(false)}, owner, domain.Settings{Mode: domain.ModeTunnel}},
		"one of each":           {domain.Choices{KillSwitch: new(false)}, owner, but(func(s *domain.Settings) { s.KillSwitch = false })},
		"transports":            {domain.Choices{Transports: picked}, owner, but(func(s *domain.Settings) { s.Transports = picked })},
		"a join to the tunnel":  {domain.JoinRequest{LAN: true, Tunnel: true}.Choices(), owner, but(func(s *domain.Settings) { s.Mode, s.KillSwitch = domain.ModeTunnel, false })},
		"a join, kill switch":   {domain.JoinRequest{Tunnel: true, KillSwitch: true}.Choices(), domain.Choices{}, domain.Settings{Mode: domain.ModeTunnel, KillSwitch: true}},
		"a join without tunnel": {domain.JoinRequest{LAN: true, KillSwitch: true}.Choices(), domain.Choices{}, domain.Settings{Mode: domain.ModeLAN}},
	} {
		if got := domain.Settle(tc.member, tc.owner); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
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
