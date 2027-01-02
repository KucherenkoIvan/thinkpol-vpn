package router_test

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/tuntest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/checksum/checksumtest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
)

var (
	sender   = router.Hearer{V4: addr("100.64.0.1"), V6: addr("fd00:1::1")}
	hearer   = router.Hearer{V4: addr("100.64.0.2"), V6: addr("fd00:1::2")}
	hearer2  = router.Hearer{V4: addr("100.64.0.3"), V6: addr("fd00:1::3")}
	deaf     = router.Hearer{V4: addr("100.64.0.4"), V6: addr("fd00:1::4")} // a peer nobody's map has as a hearer
	atHome   = "192.0.2.10"
	everyone = []string{"255.255.255.255", "100.64.0.255", "224.0.2.60", "239.255.255.250"}
)

// member is a node of the sender's space, and what its router did.
type member struct {
	r        *router.Router
	tun      *tuntest.ChannelTUN
	overlay  *router.Egress
	sent     <-chan []byte
	own      router.Hearer
	repeated [][]byte
}

// headerTUN writes over what is ahead of a packet, as Linux's does.
type headerTUN struct{ tun.Device }

func (h headerTUN) Write(bufs [][]byte, offset int) (int, error) {
	for _, b := range bufs {
		clear(b[offset-10 : offset])
	}
	return h.Device.Write(bufs, offset)
}

func newMember(t *testing.T, own router.Hearer, change func(*router.Table)) *member {
	t.Helper()
	m := &member{own: own}
	m.tun = tuntest.NewChannelTUN()
	m.r = router.New(headerTUN{m.tun.TUN()})
	t.Cleanup(func() { _ = m.r.Close() })
	m.overlay = egress(t, m.r, "overlay")
	m.sent = reads(m.overlay)
	table := router.Table{
		Overlay:          []netip.Prefix{prefix("100.64.0.0/24"), prefix("fd00:1::/64")},
		Local:            []netip.Addr{own.V4, own.V6},
		LocalSourcesOnly: true,
		Rules:            []router.Route{{Prefix: prefix("0.0.0.0/0"), Egress: m.overlay}, {Prefix: prefix("::/0"), Egress: m.overlay}},
		Broadcasts: router.Broadcasts{Own: own, Address: addr("100.64.0.255"), MTU: 1380,
			Repeat: func(p []byte) { m.repeated = append(m.repeated, bytes.Clone(p)) }},
	}
	for _, h := range []router.Hearer{sender, hearer, hearer2, deaf} {
		if h != own {
			table.Peers = append(table.Peers, router.Route{Prefix: netip.PrefixFrom(h.V4, 32), Egress: m.overlay}, router.Route{Prefix: netip.PrefixFrom(h.V6, 128), Egress: m.overlay})
			if h != deaf {
				table.Broadcasts.Hearers = append(table.Broadcasts.Hearers, h)
			}
		}
	}
	if change != nil {
		change(&table)
	}
	if err := m.r.SetTable(table); err != nil {
		t.Fatal(err)
	}
	return m
}

// says is what goes to the peers of what the member's programs send.
func (m *member) says(ps ...[]byte) (out [][]byte) {
	for _, p := range ps {
		mark := packettest.Echo(m.own.V4, deaf.V4, 9, 9, nil) // whatever goes before it has gone
		m.tun.Outbound <- bytes.Clone(p)
		m.tun.Outbound <- mark
		for q := range m.sent {
			if bytes.Equal(q, mark) {
				break
			}
			out = append(out, q)
		}
	}
	return out
}

// hears is what the member's programs get of what its peers send.
func (m *member) hears(ps ...[]byte) (out [][]byte) {
	mark := packettest.Echo(deaf.V4, m.own.V4, 9, 9, nil)
	for _, p := range ps {
		go func() {
			for _, q := range [][]byte{p, mark} {
				_, _ = m.overlay.Write([][]byte{append(make([]byte, 16), q...)}, 16)
			}
		}()
		for q := range m.tun.Inbound {
			if bytes.Equal(q, mark) {
				break
			}
			out = append(out, q)
		}
	}
	return out
}

func datagram(src netip.Addr, dst string, port uint16, size int) []byte {
	return packettest.UDPDatagram(netip.AddrPortFrom(src, 4000), netip.AddrPortFrom(addr(dst), port), bytes.Repeat([]byte{0}, size))
}

func ofProtocol(p []byte, n byte) []byte {
	if p[0]>>4 == 4 {
		p[9] = n
		binary.BigEndian.PutUint16(p[10:], binary.BigEndian.Uint16(p[10:])+uint16(17)-uint16(n))
	} else {
		p[6] = n
	}
	return p
}

// copyOf is p as a hearer gets it from from.
func copyOf(p []byte, from, to netip.Addr) []byte {
	return append(envelope(p, from, to), p...)
}

func envelope(p []byte, from, to netip.Addr) []byte {
	protocol := byte(4)
	if p[0]>>4 == 6 {
		protocol = 41
	}
	h := ofProtocol(packettest.UDPDatagram(netip.AddrPortFrom(from, 1), netip.AddrPortFrom(to, 1), p[8:])[:20], protocol)
	return h
}

// What a program sends to everybody goes to each hearer as it is, whatever its protocol, and
// to the local network once; what sets addresses, routes and names goes to neither end, sent
// or heard.
func TestWhichBroadcastsAreCarried(t *testing.T) {
	s, h := newMember(t, sender, nil), newMember(t, hearer, nil)
	icmp := func(p []byte, kind byte) []byte { p[len(p)-8] = kind; return p }
	answer := func(p []byte, head int) []byte { p[head+8+2] |= 0x80; return p }
	linkLocal := addr("fe80::1")
	type broadcast struct {
		name               string
		p                  []byte
		carried, atHomeToo bool
	}
	cases := []broadcast{
		{"a ping of everybody", ping("100.64.0.1", "255.255.255.255"), true, true},
		{"a ping of an IPv6 group", ping("fd00:1::1", "ff02::1"), true, true},
		{"an unknown protocol", ofProtocol(datagram(sender.V4, "239.1.2.3", 1, 50), 200), true, true},
		{"an unknown protocol over IPv6", ofProtocol(datagram(sender.V6, "ff05::1234", 1, 50), 200), true, true},
		{"an IPv6 group", datagram(sender.V6, "ff05::1234", 27015, 50), true, true},
		{"the router's advertisement", icmp(ping("fd00:1::1", "ff02::1"), 134), false, false},
		{"a neighbour solicitation", icmp(ping("fe80::1", "ff02::1:ff00:1"), 135), false, false},
		{"an IPv6 redirect", icmp(ping("fe80::1", "ff02::1"), 137), false, false},
		{"MLD", icmp(ping("fe80::1", "ff02::16"), 143), false, false},
		{"an IPv4 redirect", icmp(ping("100.64.0.1", "224.0.0.1"), 5), false, false},
		{"an IPv4 router's advertisement", icmp(ping("100.64.0.1", "224.0.0.1"), 9), false, false},
		{"an mDNS question", datagram(sender.V4, "224.0.0.251", 5353, 50), false, true},
		{"an mDNS answer", answer(datagram(sender.V4, "224.0.0.251", 5353, 50), 20), false, false},
		{"an IPv6 mDNS question", datagram(sender.V6, "ff02::fb", 5353, 50), false, true},
		{"an IPv6 mDNS answer", answer(datagram(sender.V6, "ff02::fb", 5353, 50), 40), false, false},
		{"an LLMNR question", datagram(sender.V4, "224.0.0.252", 5355, 50), false, true},
		{"a NetBIOS question", datagram(sender.V4, "255.255.255.255", 137, 50), false, true},
		{"a NetBIOS datagram", datagram(sender.V4, "255.255.255.255", 138, 50), false, false},
		{"a UDP packet cut short", datagram(sender.V4, "255.255.255.255", 9, 0)[:24], false, false},
		{"options in the header", func() []byte { p := datagram(sender.V4, "224.0.2.60", 9, 50); p[0] = 0x46; return p }(), false, false},
	}
	for _, dst := range everyone {
		cases = append(cases, broadcast{"a program's to " + dst, datagram(sender.V4, dst, 27015, 50), true, dst != "100.64.0.255"})
	}
	for _, port := range []uint16{67, 68, 520, 646, 698, 1985, 2029, 3222, 6696} {
		cases = append(cases, broadcast{"UDP of the network's own", datagram(sender.V4, "255.255.255.255", port, 50), false, false})
	}
	for _, port := range []uint16{546, 547, 521} {
		cases = append(cases, broadcast{"UDP of the IPv6 network's own", datagram(linkLocal, "ff02::1:2", port, 50), false, false})
	}
	for _, protocol := range []byte{2, 4, 9, 41, 47, 88, 89, 103, 112, 124} {
		cases = append(cases, broadcast{"a protocol of the network's own", ofProtocol(datagram(sender.V4, "224.0.0.5", 1, 50), protocol), false, false})
	}
	for _, header := range []byte{0, 4, 41, 43, 44, 47, 60, 89, 103, 112} {
		cases = append(cases, broadcast{"a header of the IPv6 network's own", ofProtocol(datagram(sender.V6, "ff02::5", 1, 50), header), false, false})
	}
	for _, tc := range cases {
		s.repeated = nil
		copies := s.says(tc.p)
		if tc.carried != (len(copies) == 2) || !tc.carried && len(copies) != 0 {
			t.Errorf("%s (%x): %d copies, carried %v", tc.name, tc.p, len(copies), tc.carried)
		}
		for i, c := range copies {
			to := []router.Hearer{hearer, hearer2}[i]
			if got, ok := packettest.Parse(c); !ok || got.Src != sender.V4 || got.Dst != to.V4 || !checksumtest.OK(c) || !bytes.Equal(c[20:], tc.p) {
				t.Errorf("%s: copy %d is %x", tc.name, i, c)
			}
		}
		if got := len(s.repeated) == 1 && bytes.Equal(s.repeated[0], tc.p); got != tc.atHomeToo || len(s.repeated) > 1 {
			t.Errorf("%s: repeated at home %x, want %v", tc.name, s.repeated, tc.atHomeToo)
		}
		from := sender.V4
		if heard := h.hears(copyOf(tc.p, from, hearer.V4)); (len(heard) == 1 && bytes.Equal(heard[0], tc.p)) != tc.carried || !tc.carried && len(heard) != 0 {
			t.Errorf("%s: a hearer's programs got %x, carried %v", tc.name, heard, tc.carried)
		}
	}
	if got := h.r.Counters().NotLocal; got != 0 {
		t.Errorf("%d of what was heard also count as meant for another node", got)
	}
	if len(h.repeated) != 0 {
		t.Errorf("a hearer repeated %d at home", len(h.repeated))
	}
	if out := h.says(); len(out) != 0 {
		t.Errorf("a hearer sent %d on", len(out))
	}
}

// A hearer takes a member's own broadcasts alone, and only to everybody: not in another's
// name, and nothing that reaches the machine otherwise.
func TestAHearerTakesOnlyTheSendersOwn(t *testing.T) {
	h := newMember(t, hearer, nil)
	good := datagram(sender.V4, "255.255.255.255", 27015, 50)
	if got := h.hears(copyOf(good, sender.V4, hearer.V4)); len(got) != 1 {
		t.Fatalf("a member's own: %x", got)
	}
	for name, c := range map[string][]byte{
		"another hearer's name":        copyOf(datagram(hearer2.V4, "255.255.255.255", 27015, 50), sender.V4, hearer.V4),
		"another hearer's IPv6 name":   copyOf(datagram(hearer2.V6, "ff02::1", 27015, 50), sender.V4, hearer.V4),
		"the hearer's own name":        copyOf(datagram(hearer.V4, "255.255.255.255", 27015, 50), sender.V4, hearer.V4),
		"a home address":               copyOf(datagram(addr(atHome), "255.255.255.255", 27015, 50), sender.V4, hearer.V4),
		"a peer that isn't a hearer":   copyOf(datagram(deaf.V4, "255.255.255.255", 27015, 50), deaf.V4, hearer.V4),
		"to the hearer's address":      copyOf(datagram(sender.V4, "100.64.0.2", 27015, 50), sender.V4, hearer.V4),
		"to an address at home":        copyOf(datagram(sender.V4, "192.0.2.255", 27015, 50), sender.V4, hearer.V4),
		"for another node":             copyOf(good, sender.V4, hearer2.V4),
		"not in a copy":                good,
		"a copy in a copy":             copyOf(copyOf(good, sender.V4, addr("255.255.255.255")), sender.V4, hearer.V4),
		"cut short":                    copyOf(good[:12], sender.V4, hearer.V4),
		"a group's, to nobody's group": copyOf(datagram(sender.V4, "100.64.1.255", 27015, 50), sender.V4, hearer.V4),
	} {
		got := h.hears(c)
		// What is no copy of a broadcast is a packet like any other: the OS has no use for it.
		if slices.ContainsFunc(got, func(p []byte) bool { return !bytes.Equal(p, c) || p[9] != 4 && p[9] != 41 }) {
			t.Errorf("%s: the programs got %x", name, got)
		}
	}
}

func TestBroadcastsInAnothersNameAreNotSent(t *testing.T) {
	s := newMember(t, sender, nil)
	for _, src := range []string{atHome, "100.64.0.2", "169.254.1.1", "0.0.0.0", "fd00:1::2"} {
		dst := "255.255.255.255"
		if addr(src).Is6() {
			dst = "ff02::1"
		}
		if out := s.says(datagram(addr(src), dst, 27015, 50)); len(out)+len(s.repeated) != 0 {
			t.Errorf("from %s: %d sent, %d repeated", src, len(out), len(s.repeated))
		}
	}
	p := datagram(addr("fe80::1"), "ff02::1234", 27015, 51)
	out := s.says(p)
	if len(out) != 2 {
		t.Fatalf("from a link-local address: %d copies", len(out))
	}
	if got, _ := packettest.Parse(out[0][20:]); got.Src != sender.V6 || !checksumtest.OK(out[0][20:]) {
		t.Errorf("from a link-local address: %x", out[0])
	}
	if len(s.repeated) != 1 || !bytes.Equal(s.repeated[0], p) {
		t.Errorf("from a link-local address, at home: %x", s.repeated)
	}
}

// Without hearers a broadcast is a packet like any other, and nobody's is taken out of its copy.
func TestWithoutHearersThereAreNoBroadcasts(t *testing.T) {
	m := newMember(t, sender, func(t *router.Table) { t.Broadcasts.Hearers = nil })
	p := datagram(sender.V4, "255.255.255.255", 27015, 50)
	if out := m.says(p); len(out) != 1 || !bytes.Equal(out[0], p) || len(m.repeated) != 0 {
		t.Errorf("sent %x, repeated %x; want what the rules say", out, m.repeated)
	}
	c := copyOf(datagram(hearer.V4, "255.255.255.255", 27015, 50), hearer.V4, sender.V4)
	if got := m.hears(c); len(got) != 1 || !bytes.Equal(got[0], c) {
		t.Errorf("the programs got %x", got)
	}
}

// pieces cuts p as an OS does for an MTU.
func pieces(p []byte, mtu int, id uint16) (out [][]byte) {
	body, each := p[20:], (mtu-20)&^7
	for at := 0; at < len(body); at += each {
		end := min(at+each, len(body))
		q := append(bytes.Clone(p[:20]), body[at:end]...)
		binary.BigEndian.PutUint16(q[2:], uint16(len(q)))
		binary.BigEndian.PutUint16(q[4:], id)
		place := uint16(at / 8)
		if end < len(body) {
			place |= 0x2000
		}
		binary.BigEndian.PutUint16(q[6:], place)
		out = append(out, q)
	}
	return out
}

// whole puts a packet's pieces together; nil if one is missing.
func whole(t *testing.T, ps [][]byte) []byte {
	t.Helper()
	slices.SortFunc(ps, func(a, b []byte) int {
		return int(binary.BigEndian.Uint16(a[6:])&0x1fff) - int(binary.BigEndian.Uint16(b[6:])&0x1fff)
	})
	var body []byte
	for i, p := range ps {
		at := int(binary.BigEndian.Uint16(p[6:])&0x1fff) * 8
		more := p[6]&0x20 != 0
		if at != len(body) || more != (i < len(ps)-1) || binary.BigEndian.Uint16(p[4:]) != binary.BigEndian.Uint16(ps[0][4:]) {
			return nil
		}
		body = append(body, p[20:]...)
	}
	return body
}

func TestLongBroadcasts(t *testing.T) {
	s, h := newMember(t, sender, nil), newMember(t, hearer, nil)
	long := packettest.UDPDatagram(netip.AddrPortFrom(sender.V4, 4000), netip.MustParseAddrPort("239.1.2.3:27015"), bytes.Repeat([]byte("thinkpol"), 400))
	hears := func(ps ...[]byte) (out [][]byte) {
		for _, c := range s.says(ps...) {
			if len(c) > 1380 {
				t.Errorf("a copy of %d bytes", len(c))
			}
			if p, _ := packettest.Parse(c); p.Dst == hearer.V4 {
				out = append(out, h.hears(c)...)
			}
		}
		return out
	}
	if got := hears(pieces(long, 1380, 7)...); !bytes.Equal(whole(t, got), long[20:]) {
		t.Errorf("a long packet came in %d pieces that don't make it", len(got))
	}
	one := datagram(sender.V4, "239.1.2.3", 27015, 1380-28) // fits the TUN, not with the header of a copy
	one[6] |= 0x40
	a, b := hears(one), hears(one)
	if !bytes.Equal(whole(t, a), one[20:]) || !bytes.Equal(whole(t, b), one[20:]) {
		t.Errorf("a packet as long as the MTU came in %d and %d pieces that don't make it", len(a), len(b))
	} else if bytes.Equal(a[0][4:6], b[0][4:6]) {
		t.Error("the pieces of two packets have one id")
	}
	ps := pieces(long, 1380, 8)
	if got := hears(ps[1:]...); len(got) != 0 {
		t.Errorf("pieces without the first: %d heard", len(got))
	}
	dhcp := pieces(datagram(sender.V4, "255.255.255.255", 67, 3000), 1380, 9)
	if got := hears(dhcp...); len(got) != 0 {
		t.Errorf("DHCP in pieces: %d heard", len(got))
	}
	for _, p := range dhcp {
		if got := h.hears(copyOf(p, sender.V4, hearer.V4)); len(got) != 0 {
			t.Errorf("a sender that doesn't hold to the rule: DHCP in pieces is heard")
		}
	}
	if got := hears(datagram(sender.V6, "ff05::1234", 27015, 1380-48)); len(got) != 0 || s.r.Counters().TooLarge != 1 {
		t.Errorf("IPv6 as long as the MTU: %d heard, %d too large", len(got), s.r.Counters().TooLarge)
	}
}

// A megabit a second for all copies of a sender, and for all that a hearer hears: a second's
// worth may come at once.
func TestTheLimitOfBroadcasts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, h := newMember(t, sender, nil), newMember(t, hearer, nil)
		p := datagram(sender.V4, "255.255.255.255", 27015, 972) // 1000 bytes, 1020 in a copy
		for _, c := range []struct {
			name       string
			m          *member
			flood      func() int
			of, atOnce int // packets
		}{
			{"sent", s, func() int { return len(s.says(slices.Repeat([][]byte{p}, 200)...)) }, 400, 125000/1020 + 1},
			{"heard", h, func() int {
				return len(h.hears(slices.Repeat([][]byte{copyOf(p, sender.V4, hearer.V4)}, 200)...))
			}, 200, 125},
		} {
			first := c.flood()
			if first != c.atOnce {
				t.Errorf("%s at once: %d, want %d", c.name, first, c.atOnce)
			}
			bubble.Pass(500 * time.Millisecond)
			second := c.flood()
			if second < c.atOnce/2-1 || second > c.atOnce/2+1 {
				t.Errorf("%s half a second later: %d, want about %d", c.name, second, c.atOnce/2)
			}
			if lost := c.m.r.Counters().OverLimit; lost != uint64(2*c.of-first-second) {
				t.Errorf("%s: %d and %d of %d got through, and %d are counted over the limit", c.name, first, second, c.of, lost)
			}
		}
		if got := len(s.repeated); got != 400 {
			t.Errorf("repeated at home: %d, want all 400", got)
		}
		if got := h.hears(ping("100.64.0.4", "100.64.0.2")); len(got) != 1 {
			t.Error("the limit holds up the rest")
		}
	})
}
