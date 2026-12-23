package main

import (
	"errors"
	"net/netip"
	"testing"
)

func TestAFilterTouchesOnlyTheProbe(t *testing.T) {
	server := netip.MustParseAddrPort("192.0.2.1:53")
	mine := flow{protocol: 6, localPort: 50000, server: server}
	without := func(change func(*flow)) *flow {
		f := mine
		change(&f)
		return &f
	}
	for name, tc := range map[string]struct {
		f               filter
		static, dynamic bool // allowed in a session that outlives the probe, in one that doesn't
	}{
		"nobody's":                       {filter{block: true}, false, false},
		"nobody's, to one address":       {filter{block: true, to: []netip.Addr{server.Addr()}}, false, false},
		"nobody's, however narrow else":  {filter{block: true, weight: 15, transport: true, exceptGroups: true}, false, false},
		"the probe's program":            {filter{block: true, program: true}, true, true},
		"a slot below those cleaned up":  {filter{slot: -1, program: true}, false, false},
		"a slot above those cleaned up":  {filter{slot: slots, program: true}, false, false},
		"the last slot":                  {filter{slot: slots - 1, program: true}, true, true},
		"the DNS client, everywhere":     {filter{block: true, dnsClient: true}, false, false},
		"the DNS client, another server": {filter{block: true, dnsClient: true, to: []netip.Addr{server.Addr()}}, false, false},
		"the DNS client, two servers":    {filter{block: true, dnsClient: true, to: []netip.Addr{dnsServer.Addr(), server.Addr()}}, false, false},
		"the DNS client, our server":     {filter{block: true, dnsClient: true, to: []netip.Addr{dnsServer.Addr()}}, false, true},
		"one connection":                 {filter{block: true, flow: &mine}, false, true},
		"any protocol":                   {filter{block: true, flow: without(func(f *flow) { f.protocol = 0 })}, false, false},
		"any local port":                 {filter{block: true, flow: without(func(f *flow) { f.localPort = 0 })}, false, false},
		"any server":                     {filter{block: true, flow: without(func(f *flow) { f.server = netip.AddrPort{} })}, false, false},
	} {
		if err := tc.f.check(true); (err == nil) != tc.static {
			t.Errorf("%s, static: %v", name, err)
		}
		if err := tc.f.check(false); (err == nil) != tc.dynamic {
			t.Errorf("%s, dynamic: %v", name, err)
		}
	}
}

func TestCleanupGoesOnPastAFailure(t *testing.T) {
	var done int
	ok := func() error { done++; return nil }
	err := undoAll([]step{
		{"a", ok},
		{"b", func() error { return errors.New("stuck") }},
		{"c", func() error { panic("broken") }},
		{"d", ok},
	})
	if done != 2 || err == nil {
		t.Errorf("%d of 2 steps ran, error %v", done, err)
	}
	if err := undoAll([]step{{"a", ok}}); err != nil {
		t.Errorf("nothing left, but: %v", err)
	}
}
