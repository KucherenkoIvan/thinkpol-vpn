package netcfg

import (
	"testing"
	"unsafe"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

// The messages Apply writes read back as the routes they add, as the
// kernel would report them (KAME-embedded zones included).
func TestRouteMessagesRoundTrip(t *testing.T) {
	for _, r := range []kroute{
		{dst: pfx("10.0.0.0/8"), gw: ip("192.168.1.1"), flags: unix.RTF_UP | unix.RTF_GATEWAY | unix.RTF_STATIC | routeFlag},
		{dst: pfx("203.0.113.9/32"), gw: ip("192.168.1.1"), flags: unix.RTF_UP | unix.RTF_GATEWAY | unix.RTF_HOST | routeFlag},
		{dst: pfx("0.0.0.0/1"), link: 20, index: 20, flags: unix.RTF_UP | unix.RTF_STATIC | routeFlag},
		{dst: pfx("128.0.0.0/1"), link: 20, index: 20, flags: unix.RTF_UP | unix.RTF_STATIC | routeFlag},
		{dst: pfx("8000::/1"), gw: ip("::1"), flags: unix.RTF_UP | unix.RTF_REJECT | unix.RTF_GATEWAY | routeFlag},
		{dst: pfx("2001:db8::/32"), gw: ip("fe80::1"), gwZone: 11, index: 11, flags: unix.RTF_UP | unix.RTF_GATEWAY | routeFlag},
		{dst: pfx("fd12:3456:789a::/48"), link: 20, index: 20, flags: unix.RTF_UP | routeFlag},
		{dst: pfx("2001:db8::1/128"), gw: ip("fe80::1"), gwZone: 4, index: 4, flags: unix.RTF_UP | unix.RTF_GATEWAY | unix.RTF_HOST},
		// route -n add -host 203.0.113.53 192.168.1.1 -ifscope en0: the
		// scope in rtm_index.
		{dst: pfx("203.0.113.53/32"), gw: ip("192.168.1.1"), index: 11, flags: unix.RTF_UP | unix.RTF_GATEWAY | unix.RTF_HOST | unix.RTF_STATIC | unix.RTF_IFSCOPE | routeFlag},
	} {
		b, err := routeMessage(unix.RTM_ADD, r, 7).Marshal()
		if err != nil {
			t.Fatalf("%v: %v", r, err)
		}
		msgs, err := route.ParseRIB(route.RIBTypeRoute, b)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("%v: %v, %d messages", r, err, len(msgs))
		}
		rm := msgs[0].(*route.RouteMessage)
		got, ok := kernelRoute(rm)
		if !ok || got != r {
			t.Errorf("round trip of %v (%+v): %+v, %v", r, r, got, ok)
		}
		if r.flags&unix.RTF_IFSCOPE != 0 && (rm.Index != r.index || got.key().scope != r.index) {
			t.Errorf("%v: scope %d, key %v", r, rm.Index, got.key())
		}
		if rm.Type != unix.RTM_ADD || rm.Seq != 7 {
			t.Errorf("%v: type %d seq %d", r, rm.Type, rm.Seq)
		}
		if r.dst.Bits() == r.dst.Addr().BitLen() && rm.Addrs[unix.RTAX_NETMASK] != nil {
			t.Errorf("%v: a host route with a netmask", r)
		}
	}
}

func TestMaskBits(t *testing.T) {
	for _, tc := range []struct {
		b    []byte
		n    int
		okay bool
	}{
		{[]byte{255, 255, 255, 0}, 24, true},
		{[]byte{255, 240}, 12, true}, // cut short by the kernel
		{[]byte{128, 0, 0, 0}, 1, true},
		{[]byte{0, 0, 0, 0}, 0, true},
		{[]byte{}, 0, true},
		{[]byte{255, 0, 255, 0}, 0, false},
		{[]byte{254, 1}, 0, false},
		{[]byte{0x0f}, 0, false},
	} {
		n, ok := maskBits(tc.b)
		if ok != tc.okay || ok && n != tc.n {
			t.Errorf("%v: %d, %v; want %d, %v", tc.b, n, ok, tc.n, tc.okay)
		}
	}
	for _, p := range []string{"0.0.0.0/0", "10.0.0.0/8", "100.64.0.0/10", "1.2.3.4/32", "::/0", "fd00::/7", "2001:db8::/33", "::1/128"} {
		m := maskOf(pfx(p))
		b := m.AsSlice()
		if n, ok := maskBits(b); !ok || n != pfx(p).Bits() {
			t.Errorf("mask of %s is %v: %d, %v", p, m, n, ok)
		}
	}
}

func TestRoutingEventKinds(t *testing.T) {
	rm := func(typ, flags int) route.Message { return &route.RouteMessage{Type: typ, Flags: flags} }
	for _, tc := range []struct {
		m    route.Message
		want watchEvent
	}{
		{&route.InterfaceMessage{Type: unix.RTM_IFINFO}, eventLink},
		{&route.InterfaceAddrMessage{Type: unix.RTM_NEWADDR}, eventAddress},
		{&route.InterfaceAddrMessage{Type: unix.RTM_DELADDR}, eventAddress},
		{rm(unix.RTM_ADD, unix.RTF_UP|unix.RTF_GATEWAY), eventRoute},                               // a default or a classless route
		{rm(unix.RTM_CHANGE, unix.RTF_UP|unix.RTF_GATEWAY), eventRoute},                            // another's, changed
		{rm(unix.RTM_DELETE, unix.RTF_UP|unix.RTF_STATIC), eventRoute},                             // another's, deleted
		{rm(unix.RTM_CHANGE, unix.RTF_UP|unix.RTF_GATEWAY|routeFlag), eventOwnRoute},               // ours, changed in place
		{rm(unix.RTM_DELETE, unix.RTF_UP|unix.RTF_STATIC|routeFlag), eventOwnRoute},                // ours, deleted
		{rm(unix.RTM_DELETE, unix.RTF_UP|unix.RTF_HOST|unix.RTF_IFSCOPE|routeFlag), eventOwnRoute}, // ours, scoped, deleted
		{rm(unix.RTM_ADD, unix.RTF_UP|unix.RTF_STATIC|routeFlag), eventNone},                       // ours (or another owner's), added
		{rm(unix.RTM_ADD, unix.RTF_UP|unix.RTF_HOST|unix.RTF_WASCLONED), eventNone},
		{rm(unix.RTM_DELETE, unix.RTF_UP|unix.RTF_GATEWAY|unix.RTF_IFSCOPE), eventNone},
		{routeMessage(unix.RTM_ADD, kroute{dst: pfx("0.0.0.0/0"), gw: ip("192.0.2.1"), flags: unix.RTF_UP | unix.RTF_GATEWAY | unix.RTF_IFSCOPE}, 1), eventRoute},
		{routeMessage(unix.RTM_ADD, kroute{dst: pfx("198.51.100.0/24"), gw: ip("192.0.2.1"), flags: unix.RTF_UP | unix.RTF_GATEWAY | unix.RTF_IFSCOPE}, 1), eventNone},
		{rm(unix.RTM_GET, unix.RTF_UP), eventNone},
		{rm(unix.RTM_MISS, 0), eventNone},
	} {
		if got := eventOf(tc.m); got != tc.want {
			t.Errorf("%+v: event %v, want %v", tc.m, got, tc.want)
		}
	}
}

func TestTheIoctlArgumentsHaveTheKernelsSizes(t *testing.T) {
	// SIOCAIFADDR_IN6 as <netinet6/in6_var.h> defines it.
	if siocAIFADDRIn6 != 0x8080691a {
		t.Errorf("SIOCAIFADDR_IN6 %#x", siocAIFADDRIn6)
	}
	for name, tc := range map[string]struct{ req, size uintptr }{
		"SIOCAIFADDR":  {unix.SIOCAIFADDR, unsafe.Sizeof(ifaliasreq{})},
		"SIOCDIFADDR":  {unix.SIOCDIFADDR, unsafe.Sizeof(ifreqAddr{})},
		"SIOCSIFFLAGS": {unix.SIOCSIFFLAGS, unsafe.Sizeof(ifreqFlags{})},
		"SIOCGIFFLAGS": {unix.SIOCGIFFLAGS, unsafe.Sizeof(ifreqFlags{})},
	} {
		if got := tc.req >> 16 & 0x1fff; got != tc.size {
			t.Errorf("%s takes %d bytes, its argument has %d", name, got, tc.size)
		}
	}
}

// One read's messages are counted by kind, each one, and call for an
// Apply when any counts; a read that can't be parsed counts as lost.
func TestTallyCountsEachMessageOfARead(t *testing.T) {
	msg := func(typ, flags int) []byte {
		b, err := routeMessage(typ, kroute{dst: pfx("198.51.100.0/24"), gw: ip("192.0.2.1"), flags: flags}, 1).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var read []byte
	for _, b := range [][]byte{
		msg(unix.RTM_ADD, unix.RTF_UP|unix.RTF_GATEWAY),                    // another's
		msg(unix.RTM_DELETE, unix.RTF_UP|unix.RTF_GATEWAY),                 // another's
		msg(unix.RTM_CHANGE, unix.RTF_UP|unix.RTF_GATEWAY|routeFlag),       // ours
		msg(unix.RTM_ADD, unix.RTF_UP|unix.RTF_GATEWAY|routeFlag),          // ours, added: no event
		msg(unix.RTM_ADD, unix.RTF_UP|unix.RTF_GATEWAY|unix.RTF_WASCLONED), // a clone: no event
	} {
		read = append(read, b...)
	}
	var events watchTally
	if !tally(read, &events) {
		t.Error("a read with routes of others' and ours calls for no Apply")
	}
	if got, want := events.events(), (WatchEvents{Routes: 2, OwnRoutes: 1}); got != want {
		t.Errorf("counted %+v, want %+v", got, want)
	}

	quiet := append(msg(unix.RTM_ADD, unix.RTF_UP|unix.RTF_GATEWAY|routeFlag), msg(unix.RTM_GET, unix.RTF_UP)...)
	if tally(quiet, &events) {
		t.Error("a read of our own add and a lookup calls for an Apply")
	}
	cut := msg(unix.RTM_ADD, unix.RTF_UP|unix.RTF_GATEWAY)
	if !tally(cut[:len(cut)-1], &events) { // shorter than its header says
		t.Error("an unparsable read calls for no Apply")
	}
	if got, want := events.events(), (WatchEvents{Routes: 2, OwnRoutes: 1, Lost: 1}); got != want {
		t.Errorf("after a quiet read and an unparsable one: %+v, want %+v", got, want)
	}
}
