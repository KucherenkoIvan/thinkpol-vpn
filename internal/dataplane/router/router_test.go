package router_test

import (
	"bytes"
	"errors"
	"net/netip"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/tuntest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/checksum/checksumtest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
)

const wait = 5 * time.Second

func addr(s string) netip.Addr     { return netip.MustParseAddr(s) }
func prefix(s string) netip.Prefix { return netip.MustParsePrefix(s) }

func newRouter(t *testing.T) (*router.Router, *tuntest.ChannelTUN) {
	t.Helper()
	ch := tuntest.NewChannelTUN()
	r := router.New(ch.TUN())
	t.Cleanup(func() { _ = r.Close() })
	return r, ch
}

func egress(t *testing.T, r *router.Router, name string) *router.Egress {
	t.Helper()
	e, err := r.NewEgress(name, 1400)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// reads collects what a WireGuard device would read from an egress.
func reads(e *router.Egress) <-chan []byte {
	out := make(chan []byte, 64)
	go func() {
		defer close(out)
		bufs := make([][]byte, e.BatchSize())
		for i := range bufs {
			bufs[i] = make([]byte, 16+router.MaxPacket)
		}
		sizes := make([]int, len(bufs))
		for {
			n, err := e.Read(bufs, sizes, 16)
			for i := range n {
				out <- bytes.Clone(bufs[i][16 : 16+sizes[i]])
			}
			if err != nil {
				return
			}
		}
	}()
	return out
}

func ping(src, dst string) []byte { return packettest.Echo(addr(src), addr(dst), 1, 1, nil) }

// The router is ready for one WireGuard device per egress: two egresses,
// overlay addresses classified before any rule, rules by longest prefix.
func TestRoutesEachDestinationToItsEgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, ch := newRouter(t)
		overlay, exit := egress(t, r, "overlay"), egress(t, r, "chain-exit1")
		err := r.SetTable(router.Table{
			Overlay: []netip.Prefix{prefix("100.64.0.0/16"), prefix("fd00:1::/48")},
			Peers: []router.Route{
				{Prefix: prefix("100.64.0.2/32"), Egress: overlay},
				{Prefix: prefix("fd00:1::2/128"), Egress: overlay},
				{Prefix: prefix("100.64.0.3/32"), Egress: exit}, // an exit is also an overlay peer
			},
			Rules: []router.Route{
				{Prefix: prefix("0.0.0.0/0"), Egress: exit},
				{Prefix: prefix("::/0"), Egress: exit},
				{Prefix: prefix("10.0.0.0/8"), Egress: overlay},
				{Prefix: prefix("10.1.0.0/16")}, // block
				{Prefix: prefix("10.1.5.0/24"), Direct: true},
				{Prefix: prefix("2001:db8:d::/48"), Direct: true},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		toOverlay, toExit := reads(overlay), reads(exit)

		cases := []struct {
			dst  string
			want <-chan []byte // nil: dropped
		}{
			{"100.64.0.2", toOverlay},
			{"fd00:1::2", toOverlay},
			{"100.64.0.3", toExit},
			{"100.64.0.9", nil}, // in the overlay, no peer: never to the exit's default
			{"fd00:1::9", nil},
			{"10.2.3.4", toOverlay},
			{"10.1.2.3", nil},
			{"10.1.5.5", nil}, // direct: dropped, never to the exit's default
			{"2001:db8:d::1", nil},
			{"::ffff:10.1.5.5", nil}, // IPv4-mapped: by its IPv4 address, direct, not ::/0's exit
			{"192.0.2.1", toExit},
			{"2001:db8::1", toExit},
		}
		for _, c := range cases {
			src := "100.64.0.1"
			if addr(c.dst).Is6() {
				src = "fd00:1::1"
			}
			pkt := ping(src, c.dst)
			ch.Outbound <- pkt
			if c.want == nil {
				continue
			}
			select {
			case got := <-c.want:
				if !bytes.Equal(got, pkt) {
					t.Fatalf("%s: got %x, want %x", c.dst, got, pkt)
				}
			case <-time.After(wait):
				t.Fatalf("%s: nothing arrived at its egress", c.dst)
			}
		}
		ch.Outbound <- []byte{0x45, 0} // too short for a header
		ch.Outbound <- []byte{0x10, 0, 0, 0}
		ch.Outbound <- ping("100.64.0.1", "100.64.0.2") // a marker: everything before it was handled
		<-toOverlay
		select {
		case p := <-toOverlay:
			t.Fatalf("overlay got an extra %x", p)
		case p := <-toExit:
			t.Fatalf("exit got an extra %x", p)
		default:
		}
		synctest.Wait() // an egress counts a packet once its queue took it, which may be just after its reader has it
		if c := r.Counters(); c.Routed != 7 || c.NoRoute != 2 || c.Blocked != 1 || c.Direct != 3 || c.Malformed != 2 {
			t.Fatalf("counters %+v", c)
		}
	})
}

func TestEgressWritesGoToTheTUN(t *testing.T) {
	r, ch := newRouter(t)
	a, b := egress(t, r, "a"), egress(t, r, "b")
	if err := r.SetTable(router.Table{Local: []netip.Addr{addr("100.64.0.1"), addr("fd00:1::1")}}); err != nil {
		t.Fatal(err)
	}
	for _, e := range []*router.Egress{a, b} {
		pkt := ping("100.64.0.2", "100.64.0.1")
		buf := append(make([]byte, 16), pkt...)
		written := make(chan int)
		go func() {
			n, _ := e.Write([][]byte{buf}, 16)
			written <- n
		}()
		select {
		case got := <-ch.Inbound:
			if !bytes.Equal(got, pkt) {
				t.Fatalf("TUN got %x, want %x", got, pkt)
			}
		case <-time.After(wait):
			t.Fatal("nothing reached the TUN")
		}
		if n := <-written; n != 1 {
			t.Fatalf("Write reported %d packets", n)
		}
	}
	if c := r.Counters(); c.Delivered != 2 {
		t.Fatalf("delivered %d, want 2", c.Delivered)
	}
}

// bytesTUN reports writes as Linux's TUN does: in bytes, not packets.
type bytesTUN struct {
	tun.Device
	fail error
}

func (b *bytesTUN) Write(bufs [][]byte, offset int) (int, error) {
	if b.fail != nil {
		return 0, b.fail
	}
	if _, err := b.Device.Write(bufs, offset); err != nil {
		return 0, err
	}
	n := 0
	for _, p := range bufs {
		n += len(p) - offset
	}
	return n, nil
}

// Delivered counts the packets handed to the TUN, whatever unit the TUN
// reports its write in; a write that fails counts none.
func TestDeliveredCountsPacketsWhateverTheTUNReports(t *testing.T) {
	ch := tuntest.NewChannelTUN()
	dev := &bytesTUN{Device: ch.TUN()}
	r := router.New(dev)
	t.Cleanup(func() { _ = r.Close() })
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case <-ch.Inbound:
			case <-stop:
				return
			}
		}
	}()
	e := egress(t, r, "overlay")
	if err := r.SetTable(router.Table{Local: []netip.Addr{addr("100.64.0.1")}}); err != nil {
		t.Fatal(err)
	}
	const n = 10
	batch := func() [][]byte {
		bufs := make([][]byte, n)
		for i := range bufs {
			p := packettest.UDPDatagram(netip.MustParseAddrPort("100.64.0.2:4000"), netip.MustParseAddrPort("100.64.0.1:5000"), make([]byte, 1000))
			bufs[i] = append(make([]byte, 16), p...)
		}
		return bufs
	}
	if got, err := e.Write(batch(), 16); err != nil || got != n {
		t.Fatalf("Write: %d, %v; want %d packets", got, err, n)
	}
	if s, c := e.Status(), r.Counters(); s.Delivered != n || c.Delivered != n {
		t.Fatalf("delivered %d (egress) and %d (router), want %d packets", s.Delivered, c.Delivered, n)
	}

	dev.fail = errors.New("no room")
	if _, err := e.Write(batch(), 16); err == nil {
		t.Fatal("a failed TUN write went unreported")
	}
	if s, c := e.Status(), r.Counters(); s.Delivered != n || c.Delivered != n {
		t.Fatalf("after a failed write: delivered %d (egress) and %d (router), want %d", s.Delivered, c.Delivered, n)
	}
}

// What a WireGuard device decrypts reaches the TUN only for the node's own
// addresses: a peer can't route through the node into its other networks.
func TestEgressWritesOnlyLocalDestinations(t *testing.T) {
	r, ch := newRouter(t)
	e := egress(t, r, "overlay")
	if err := r.SetTable(router.Table{Local: []netip.Addr{addr("100.64.0.1"), addr("fd00:1::1")}}); err != nil {
		t.Fatal(err)
	}
	local := ping("100.64.0.2", "100.64.0.1")
	batch := [][]byte{
		append(make([]byte, 16), ping("100.64.0.2", "192.168.1.5")...), // the peer's own source, a LAN destination
		append(make([]byte, 16), local...),
		append(make([]byte, 16), ping("fd00:1::2", "fd00:1::3")...), // another overlay node
		append(make([]byte, 16), 0x45),                              // no header
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if n, err := e.Write(batch, 16); n != len(batch) || err != nil {
			t.Errorf("Write: %d, %v; want every packet taken", n, err)
		}
	}()
	select {
	case got := <-ch.Inbound:
		if !bytes.Equal(got, local) {
			t.Fatalf("TUN got %x, want only the local packet", got)
		}
	case <-time.After(wait):
		t.Fatal("the local packet didn't reach the TUN")
	}
	<-done
	select {
	case got := <-ch.Inbound:
		t.Fatalf("TUN got a non-local packet %x", got)
	default:
	}
	if c, s := r.Counters(), e.Status(); c.NotLocal != 3 || s.NotLocal != 3 || s.Delivered != 1 {
		t.Fatalf("router %+v, egress %+v", c, s)
	}
	// Nothing local at all: nothing written, still all taken.
	if n, err := e.Write(batch[:1], 16); n != 1 || err != nil {
		t.Fatalf("Write: %d, %v", n, err)
	}
}

// On an exit (Table.Forward), the overlay device's decrypted packets for
// the internet reach the TUN too, for the node to forward; overlay
// addresses other than the node's own still don't, nor anything another
// egress decrypts for the internet.
func TestForwardingEgressDeliversTheInternet(t *testing.T) {
	r, ch := newRouter(t)
	overlay, exit := egress(t, r, "overlay"), egress(t, r, "exit-1")
	table := router.Table{
		Overlay: []netip.Prefix{prefix("100.64.0.0/10"), prefix("fd00:1::/48")},
		Local:   []netip.Addr{addr("100.64.0.1"), addr("fd00:1::1")},
		Forward: []*router.Egress{overlay},
	}
	if err := r.SetTable(table); err != nil {
		t.Fatal(err)
	}
	pkt := func(src, dst string) []byte {
		return append(make([]byte, 16), packettest.Echo(addr(src), addr(dst), 1, 1, nil)...)
	}
	internet4, internet6 := pkt("100.64.0.2", "192.0.2.1"), pkt("fd00:1::2", "2001:db8::1")
	write := func(e *router.Egress, batch ...[]byte) {
		t.Helper()
		if n, err := e.Write(batch, 16); n != len(batch) || err != nil {
			t.Errorf("Write: %d, %v; want every packet taken", n, err)
		}
	}
	written := make(chan struct{})
	go func() {
		defer close(written)
		write(overlay,
			internet4,
			pkt("100.64.0.2", "100.64.0.3"),      // another overlay node
			pkt("fd00:1::2", "fd00:1::3"),        // the same, IPv6
			pkt("fd00:1::2", "::ffff:192.0.2.1"), // IPv4-mapped: no network routes it
			internet6)
	}()
	for _, want := range [][]byte{internet4[16:], internet6[16:]} {
		select {
		case got := <-ch.Inbound:
			if !bytes.Equal(got, want) {
				t.Fatalf("TUN got %x, want %x", got, want)
			}
		case <-time.After(wait):
			t.Fatal("an internet packet didn't reach the TUN")
		}
	}
	<-written
	if s := overlay.Status(); s.Delivered != 2 || s.Forwarded != 2 || s.NotLocal != 3 || r.Counters().Forwarded != 2 {
		t.Fatalf("overlay egress %+v", s)
	}
	// A chain's exit device isn't forwarding: what it decrypts for the
	// internet is dropped.
	write(exit, pkt("192.0.2.9", "198.51.100.1"))
	if s := exit.Status(); s.Delivered != 0 || s.NotLocal != 1 {
		t.Fatalf("exit egress %+v", s)
	}
	// Forwarding goes with the table.
	table.Forward = nil
	if err := r.SetTable(table); err != nil {
		t.Fatal(err)
	}
	write(overlay, internet4)
	if s := overlay.Status(); s.Delivered != 2 || s.NotLocal != 4 {
		t.Fatalf("overlay egress without forwarding %+v", s)
	}
	select {
	case got := <-ch.Inbound:
		t.Fatalf("TUN got %x without forwarding", got)
	default:
	}
	// An egress of another router can't forward.
	other, _ := newRouter(t)
	if err := r.SetTable(router.Table{Forward: []*router.Egress{egress(t, other, "overlay")}}); err == nil {
		t.Fatal("a forwarding egress of another router was taken")
	}
}

// An exit without the kernel's forwarding: the outlet gets what goes to the internet, and names'
// questions, and what it gives back goes to a peer or nowhere.
func TestTheOutlet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, ch := newRouter(t)
		overlay := egress(t, r, "overlay")
		type port = netip.AddrPort
		at := netip.MustParseAddrPort
		udp := func(from, to port) []byte {
			return append(make([]byte, 16), packettest.UDPDatagram(from, to, []byte("x"))...)
		}
		var let [][]byte
		err := r.SetTable(router.Table{
			Overlay: []netip.Prefix{prefix("100.64.0.0/10"), prefix("fd00:1::/48")},
			Local:   []netip.Addr{addr("100.64.0.1"), addr("fd00:1::1")},
			Peers:   []router.Route{{Prefix: prefix("100.64.0.2/32"), Egress: overlay}, {Prefix: prefix("fd00:1::2/128"), Egress: overlay}},
			Outlet: func(bufs [][]byte, offset int) {
				for _, b := range bufs {
					let = append(let, bytes.Clone(b[offset:]))
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		peer, peer6 := at("100.64.0.2:4000"), at("[fd00:1::2]:4000")
		out := [][]byte{
			udp(peer, at("192.0.2.1:9")), udp(peer6, at("[2001:db8::1]:9")), // the internet
			udp(peer, at("100.64.0.1:53")), udp(peer6, at("[fd00:1::1]:53")), // the resolver
		}
		own := udp(peer, at("100.64.0.1:9"))
		batch := [][]byte{
			out[0], own, out[1],
			udp(peer, at("100.64.0.3:9")),                   // another overlay node
			udp(peer, at("100.64.0.3:53")),                  // its port 53
			udp(at("100.64.0.9:4000"), at("192.0.2.1:9")),   // no peer's
			udp(at("198.51.100.1:4000"), at("192.0.2.1:9")), // a stranger's
			udp(peer6, at("[::ffff:192.0.2.1]:9")),
			out[2], out[3],
		}
		got := make(chan []byte, 1)
		go func() { got <- <-ch.Inbound }()
		if n, err := overlay.Write(batch, 16); n != len(batch) || err != nil {
			t.Errorf("Write: %d, %v", n, err)
		}
		if p := <-got; !bytes.Equal(p, own[16:]) {
			t.Errorf("the TUN got %x", p)
		}
		if len(let) != len(out) {
			t.Fatalf("the outlet got %d packets", len(let))
		}
		for i, p := range out {
			if !bytes.Equal(let[i], p[16:]) {
				t.Errorf("the outlet's packet %d is %x", i, let[i])
			}
		}
		if s := overlay.Status(); s.Delivered != 1 || s.Forwarded != 4 {
			t.Errorf("%+v", s)
		}

		answers := reads(overlay)
		for _, c := range []struct {
			from, to port
			goes     bool
		}{
			{at("192.0.2.1:9"), peer, true},
			{at("[2001:db8::1]:9"), peer6, true},
			{at("100.64.0.1:53"), peer, true},
			{at("100.64.0.1:22"), peer, false},
			{at("100.64.0.2:53"), peer, false},
			{at("100.64.0.3:9"), peer, false},
			{at("[::ffff:100.64.0.3]:9"), peer6, false},
			{at("192.0.2.1:9"), at("100.64.0.3:9"), false},
			{at("192.0.2.1:9"), at("198.51.100.1:9"), false},
			{at("192.0.2.1:9"), at("100.64.0.1:9"), false},
		} {
			p := udp(c.from, c.to)[16:]
			r.Answer(p)
			synctest.Wait()
			select {
			case got := <-answers:
				if !c.goes || !bytes.Equal(got, p) {
					t.Errorf("%v to %v: the peer got %x", c.from, c.to, got)
				}
			default:
				if c.goes {
					t.Errorf("%v to %v: nothing", c.from, c.to)
				}
			}
		}
		r.Answer([]byte{0x45})
		if err := r.SetTable(router.Table{Peers: []router.Route{{Prefix: prefix("100.64.0.2/32"), Egress: overlay}}}); err != nil {
			t.Fatal(err)
		}
		r.Answer(udp(at("192.0.2.1:9"), peer)[16:])
		synctest.Wait()
		if len(answers) != 0 {
			t.Error("an answer went on without an outlet")
		}
	})
}

func TestReadHandsOverABatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, ch := newRouter(t)
		e := egress(t, r, "overlay")
		if err := r.SetTable(router.Table{Rules: []router.Route{{Prefix: prefix("0.0.0.0/0"), Egress: e}}}); err != nil {
			t.Fatal(err)
		}
		for i := range 5 {
			ch.Outbound <- packettest.Echo(addr("100.64.0.1"), addr("192.0.2.1"), 1, uint16(i), nil)
		}
		synctest.Wait() // all queued
		bufs := [][]byte{make([]byte, 200), make([]byte, 200), make([]byte, 200)}
		sizes := make([]int, 3)
		if n, err := e.Read(bufs, sizes, 16); n != 3 || err != nil {
			t.Fatalf("read %d, %v; want a full batch of 3", n, err)
		}
		if n, err := e.Read(bufs, sizes, 16); n != 2 || err != nil {
			t.Fatalf("read %d, %v; want the 2 left", n, err)
		}
		if p, ok := packettest.Parse(bufs[1][16 : 16+sizes[1]]); !ok || !packettest.IsEchoRequest(p, 1, 4) {
			t.Fatalf("second packet of the batch %+v, want the fifth ping", p)
		}
	})
}

// A slow WireGuard device loses packets; it doesn't stall the router.
func TestAFullQueueDropsInsteadOfBlocking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, ch := newRouter(t)
		slow, other := egress(t, r, "slow"), egress(t, r, "other")
		err := r.SetTable(router.Table{Rules: []router.Route{
			{Prefix: prefix("10.0.0.0/8"), Egress: slow},
			{Prefix: prefix("192.0.2.0/24"), Egress: other},
		}})
		if err != nil {
			t.Fatal(err)
		}
		for range router.QueueLen + 10 {
			ch.Outbound <- ping("100.64.0.1", "10.0.0.1")
		}
		ch.Outbound <- ping("100.64.0.1", "192.0.2.1")
		select {
		case <-reads(other):
		case <-time.After(wait):
			t.Fatal("a full queue on one egress stalled the others")
		}
		synctest.Wait()
		if c := r.Counters(); c.QueueFull != 10 || c.Routed != router.QueueLen+1 {
			t.Fatalf("counters %+v", c)
		}
		st := r.Egresses()
		if len(st) != 2 || st[1].Name != "slow" || st[1].Queued != router.QueueLen || st[1].QueueFull != 10 || st[0].Routed != 1 {
			t.Fatalf("egresses %+v", st)
		}
	})
}

func TestSetTableRefusesBadTables(t *testing.T) {
	r, _ := newRouter(t)
	other, _ := newRouter(t)
	e, foreign := egress(t, r, "e"), egress(t, other, "f")
	for name, table := range map[string]router.Table{
		"a prefix twice":        {Peers: []router.Route{{Prefix: prefix("100.64.0.2/32"), Egress: e}, {Prefix: prefix("100.64.0.2/32"), Egress: e}}},
		"another router":        {Rules: []router.Route{{Prefix: prefix("0.0.0.0/0"), Egress: foreign}}},
		"invalid prefix":        {Overlay: []netip.Prefix{{}}},
		"IPv4-mapped":           {Rules: []router.Route{{Prefix: prefix("::ffff:10.0.0.0/104"), Egress: e}}},
		"invalid local":         {Local: []netip.Addr{{}}},
		"direct with an egress": {Rules: []router.Route{{Prefix: prefix("10.0.0.0/8"), Egress: e, Direct: true}}},
	} {
		if err := r.SetTable(table); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The same prefix in two lists is fine: the overlay is decided first.
	if err := r.SetTable(router.Table{
		Overlay: []netip.Prefix{prefix("100.64.0.0/10")},
		Peers:   []router.Route{{Prefix: prefix("100.64.0.0/10"), Egress: e}},
		Rules:   []router.Route{{Prefix: prefix("100.64.0.0/10")}},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEgressMTUChangesReachWireGuard(t *testing.T) {
	r, _ := newRouter(t)
	e := egress(t, r, "overlay")
	if err := e.SetMTU(1280); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-e.Events():
		if ev != tun.EventMTUUpdate {
			t.Fatalf("event %v", ev)
		}
	case <-time.After(wait):
		t.Fatal("no MTU event")
	}
	if mtu, _ := e.MTU(); mtu != 1280 {
		t.Fatalf("MTU %d", mtu)
	}
	if err := e.SetMTU(router.MaxPacket + 1); err == nil {
		t.Fatal("an MTU above MaxPacket was accepted")
	}
}

func TestCloseUnblocksEgresses(t *testing.T) {
	r, _ := newRouter(t)
	e := egress(t, r, "overlay")
	out := reads(e)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case _, open := <-out:
		if open {
			t.Fatal("read a packet from a closed egress")
		}
	case <-time.After(wait):
		t.Fatal("Read still blocks after the router closed")
	}
	if _, err := e.Write([][]byte{make([]byte, 40)}, 0); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("write after close: %v", err)
	}
	if _, err := r.NewEgress("late", 1400); !errors.Is(err, router.ErrClosed) {
		t.Fatalf("NewEgress after close: %v", err)
	}
	if _, open := <-e.Events(); open {
		t.Fatal("events still open")
	}
}

func TestEgressNamesAreUnique(t *testing.T) {
	r, _ := newRouter(t)
	e := egress(t, r, "overlay")
	if _, err := r.NewEgress("overlay", 1400); err == nil {
		t.Fatal("a second egress named overlay")
	}
	_ = e.Close()
	egress(t, r, "overlay") // the name is free again
}

// A packet routed to an egress that closed meanwhile has no route.
func TestAClosedEgressGetsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, ch := newRouter(t)
		e := egress(t, r, "overlay")
		if err := r.SetTable(router.Table{Rules: []router.Route{{Prefix: prefix("0.0.0.0/0"), Egress: e}}}); err != nil {
			t.Fatal(err)
		}
		_ = e.Close()
		ch.Outbound <- ping("100.64.0.1", "192.0.2.1")
		synctest.Wait()
		if c := r.Counters(); c.NoRoute != 1 || c.Routed != 0 {
			t.Fatalf("counters %+v", c)
		}
	})
}

// Reflected IPv6 UDP with a bad checksum is fixed before the TUN write.
func TestReflectedIPv6UDPFixesChecksum(t *testing.T) {
	r, ch := newRouter(t)
	overlay := egress(t, r, "overlay")
	err := r.SetTable(router.Table{
		Overlay:      []netip.Prefix{prefix("fd00:1::/48")},
		Peers:        []router.Route{{Prefix: prefix("fd00:1::2/128"), Egress: overlay}},
		Rules:        []router.Route{{Prefix: prefix("::/0"), Egress: overlay}},
		Local:        []netip.Addr{addr("fd00:1::1")},
		ReflectLocal: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sp := netip.MustParseAddrPort("[fd00:1::1]:53000")
	dp := netip.MustParseAddrPort("[fd00:1::1]:53")
	pkt := packettest.UDPDatagram(sp, dp, []byte("dns"))
	pkt[46] ^= 0xff
	pkt[47] ^= 0xff
	if checksumtest.OK(pkt) {
		t.Fatal("input checksum should be bad")
	}
	ch.Outbound <- pkt
	select {
	case got := <-ch.Inbound:
		if !checksumtest.OK(got) {
			t.Fatal("reflected packet checksum not valid")
		}
	case <-time.After(wait):
		t.Fatal("no reflection")
	}
	marker := ping("fd00:1::1", "fd00:1::2")
	ch.Outbound <- marker
	select {
	case <-reads(overlay):
	case <-time.After(5 * time.Second):
		t.Fatal("marker not routed to overlay")
	}
}

// What the node sends to its own overlay address comes out of a macOS utun
// (it routes the point-to-point interface's own address into it): with
// ReflectLocal it goes back into the TUN as it was, for the OS to deliver
// to itself (a query to the node's own resolver, its answer); without, an
// overlay address no peer has is dropped as before.
func TestPacketsForTheNodeItselfAreReflected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, reflect := range []bool{true, false} {
			r, ch := newRouter(t)
			overlay := egress(t, r, "overlay")
			err := r.SetTable(router.Table{
				Overlay:      []netip.Prefix{prefix("100.64.0.0/16"), prefix("fd00:1::/48")},
				Peers:        []router.Route{{Prefix: prefix("100.64.0.2/32"), Egress: overlay}},
				Rules:        []router.Route{{Prefix: prefix("0.0.0.0/0"), Egress: overlay}},
				Local:        []netip.Addr{addr("100.64.0.1"), addr("fd00:1::1")},
				ReflectLocal: reflect,
			})
			if err != nil {
				t.Fatal(err)
			}
			toOverlay := reads(overlay)
			query := packettest.UDPDatagram(netip.MustParseAddrPort("100.64.0.1:53000"), netip.MustParseAddrPort("100.64.0.1:53"), []byte("query"))
			for _, pkt := range [][]byte{query, ping("fd00:1::1", "fd00:1::1")} {
				ch.Outbound <- pkt
				if !reflect {
					continue
				}
				select {
				case got := <-ch.Inbound:
					if !bytes.Equal(got, pkt) {
						t.Fatalf("reflected %x, want %x", got, pkt)
					}
				case <-time.After(wait):
					t.Fatal("a packet for the node itself never came back to the TUN")
				}
			}
			marker := ping("100.64.0.1", "100.64.0.2")
			ch.Outbound <- marker // everything before it was handled
			if got := <-toOverlay; !bytes.Equal(got, marker) {
				t.Fatalf("reflect=%v: the egress got %x", reflect, got)
			}
			select {
			case p := <-ch.Inbound:
				t.Fatalf("reflect=%v: the TUN got an extra %x", reflect, p)
			default:
			}
			want := router.Counters{Routed: 1, Reflected: 2}
			if !reflect {
				want = router.Counters{Routed: 1, NoRoute: 2}
			}
			synctest.Wait() // Routed counts once the queue took it, maybe just after the read
			if c := r.Counters(); c != want {
				t.Fatalf("reflect=%v: counters %+v, want %+v", reflect, c, want)
			}
		}
	})
}

// Only the OS talking to itself is reflected: a packet for a local address
// with any other source (injected on the TUN, a peer's address) is never
// delivered as if WireGuard had authenticated it. A reflection the TUN
// fails is counted.
func TestOnlyLocalToLocalIsReflected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ch := tuntest.NewChannelTUN()
		dev := &bytesTUN{Device: ch.TUN()}
		r := router.New(dev)
		t.Cleanup(func() { _ = r.Close() })
		overlay := egress(t, r, "overlay")
		err := r.SetTable(router.Table{
			Overlay:      []netip.Prefix{prefix("100.64.0.0/16")},
			Peers:        []router.Route{{Prefix: prefix("100.64.0.2/32"), Egress: overlay}},
			Local:        []netip.Addr{addr("100.64.0.1")},
			ReflectLocal: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		toOverlay := reads(overlay)
		ch.Outbound <- ping("100.64.0.2", "100.64.0.1") // a peer's source
		dev.fail = errors.New("TUN gone")
		ch.Outbound <- ping("100.64.0.1", "100.64.0.1")
		ch.Outbound <- ping("100.64.0.1", "100.64.0.2") // a marker
		<-toOverlay
		select {
		case p := <-ch.Inbound:
			t.Fatalf("the TUN got %x", p)
		default:
		}
		want := router.Counters{Routed: 1, NoRoute: 1, ReflectFailed: 1}
		synctest.Wait()
		if c := r.Counters(); c != want {
			t.Fatalf("counters %+v, want %+v", c, want)
		}
	})
}

// What the OS sends from an IPv6 link-local address (neighbour discovery,
// multicast on the TUN) never reaches WireGuard, whose peers would refuse
// it; on a device (LocalSourcesOnly) neither does any source but its own.
func TestForeignSourcesNeverReachWireGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, localOnly := range []bool{false, true} {
			r, ch := newRouter(t)
			exit := egress(t, r, "exit")
			err := r.SetTable(router.Table{
				Rules:            []router.Route{{Prefix: prefix("0.0.0.0/0"), Egress: exit}, {Prefix: prefix("::/0"), Egress: exit}},
				Local:            []netip.Addr{addr("100.64.0.1"), addr("fd00:1::1")},
				LocalSourcesOnly: localOnly,
			})
			if err != nil {
				t.Fatal(err)
			}
			toExit := reads(exit)
			ch.Outbound <- ping("fe80::5404:4dff:fe31:64ae", "ff02::16")
			ch.Outbound <- ping("fe80::1", "2001:db8::1")
			ch.Outbound <- ping("10.9.9.9", "192.0.2.1")      // not the node's
			ch.Outbound <- ping("169.254.100.1", "192.0.2.1") // an exit's root namespace
			ch.Outbound <- ping("100.64.0.1", "192.0.2.1")
			want := []string{"192.0.2.1"}
			if !localOnly {
				want = []string{"192.0.2.1", "192.0.2.1", "192.0.2.1"}
			}
			for range want {
				select {
				case <-toExit:
				case <-time.After(wait):
					t.Fatalf("localOnly=%v: too little reached the exit", localOnly)
				}
			}
			foreign := uint64(2)
			if localOnly {
				foreign = 4
			}
			synctest.Wait()
			if c := r.Counters(); c.ForeignSource != foreign || c.Routed != uint64(len(want)) {
				t.Fatalf("localOnly=%v: counters %+v", localOnly, c)
			}
		}
	})
}

// Between the node and a peer that only comes for its exit passes thinkpol's own port alone,
// to the node only while thinkpol listens there; what is forwarded and every other peer pass
// as ever.
func TestAPeerThatOnlyComesForTheExitGetsNothingElse(t *testing.T) {
	const port = 4717
	r, ch := newRouter(t)
	overlay := egress(t, r, "overlay")
	sent := reads(overlay)
	var listens atomic.Bool
	table := router.Table{
		Overlay:  []netip.Prefix{prefix("100.64.0.0/10"), prefix("fd00:1::/48")},
		Local:    []netip.Addr{addr("100.64.0.1"), addr("fd00:1::1")},
		Peers:    []router.Route{{Prefix: prefix("100.64.0.2/31"), Egress: overlay}, {Prefix: prefix("fd00:1::2/127"), Egress: overlay}},
		Forward:  []*router.Egress{overlay},
		ExitOnly: []netip.Addr{addr("100.64.0.2"), addr("fd00:1::2")},
		NodePort: port,
		Listens:  func(a netip.Addr) bool { return listens.Load() && (a == addr("100.64.0.1") || a == addr("fd00:1::1")) },
	}
	set := func(table router.Table) {
		t.Helper()
		if err := r.SetTable(table); err != nil {
			t.Fatal(err)
		}
	}
	set(table)
	// arrives is whether what a peer sent reaches the TUN, leaves whether what the node sent
	// goes to the peers: a ping that passes comes after each.
	arrives := func(p []byte) bool {
		t.Helper()
		mark := packettest.Echo(addr("100.64.0.3"), addr("100.64.0.1"), 9, 9, nil)
		go func() {
			_, _ = overlay.Write([][]byte{append(make([]byte, 16), p...), append(make([]byte, 16), mark...)}, 16)
		}()
		first := <-ch.Inbound
		if bytes.Equal(first, mark) {
			return false
		}
		<-ch.Inbound
		return bytes.Equal(first, p)
	}
	leaves := func(p []byte) bool {
		t.Helper()
		mark := packettest.Echo(addr("100.64.0.1"), addr("100.64.0.3"), 9, 9, nil)
		ch.Outbound <- p
		ch.Outbound <- mark
		first := <-sent
		if bytes.Equal(first, mark) {
			return false
		}
		<-sent
		return bytes.Equal(first, p)
	}
	at := func(a string, port uint16) netip.AddrPort { return netip.AddrPortFrom(addr(a), port) }
	fragment := func(p []byte) []byte { // the first of several
		p = bytes.Clone(p)
		p[6] |= 0x20
		return p
	}
	for _, f := range []struct{ node, exitOnly, talks, internet string }{
		{"100.64.0.1", "100.64.0.2", "100.64.0.3", "192.0.2.1"},
		{"fd00:1::1", "fd00:1::2", "fd00:1::3", "2001:db8::1"},
	} {
		in := func(from, to uint16, flags byte) []byte {
			return packettest.TCPSegment(at(f.exitOnly, from), at(f.node, to), flags)
		}
		out := func(from, to uint16, flags byte) []byte {
			return packettest.TCPSegment(at(f.node, from), at(f.exitOnly, to), flags)
		}
		for _, on := range []bool{false, true} {
			listens.Store(on)
			for _, tc := range []struct {
				what   string
				packet []byte
				passes func([]byte) bool
				want   bool
			}{
				{"a ping in", ping(f.exitOnly, f.node), arrives, false},
				{"UDP in", packettest.UDPDatagram(at(f.exitOnly, port), at(f.node, port), nil), arrives, false},
				{"TCP in to a program", in(40000, 22, packettest.SYN), arrives, false},
				{"TCP in to a program from thinkpol's port", in(port, 22, packettest.SYN), arrives, false},
				{"TCP in to thinkpol's port", in(40000, port, packettest.SYN), arrives, on},
				{"an answer in from thinkpol's port", in(port, 40000, packettest.SYN|packettest.ACK), arrives, true},
				{"to the internet", ping(f.exitOnly, f.internet), arrives, true},
				{"a ping in from one that talks", ping(f.talks, f.node), arrives, true},
				{"a ping out", ping(f.node, f.exitOnly), leaves, false},
				{"UDP out", packettest.UDPDatagram(at(f.node, port), at(f.exitOnly, port), nil), leaves, false},
				{"TCP out to a program", out(40000, 22, packettest.SYN), leaves, false},
				{"a program's answer", out(22, 40000, packettest.SYN|packettest.ACK), leaves, false},
				{"TCP out to thinkpol's port", out(40000, port, packettest.SYN), leaves, true},
				{"an answer out from thinkpol's port", out(port, 40000, packettest.SYN|packettest.ACK), leaves, true},
				{"a ping out to one that talks", ping(f.node, f.talks), leaves, true},
			} {
				if got := tc.passes(tc.packet); got != tc.want {
					t.Errorf("%s, %s, thinkpol listens %v: passes %v, want %v", f.node, tc.what, on, got, tc.want)
				}
			}
		}
	}
	if arrives(fragment(packettest.TCPSegment(at("100.64.0.2", 40000), at("100.64.0.1", port), packettest.SYN))) {
		t.Error("a fragment passed")
	}
	if c := r.Counters(); c.NotLocal == 0 || c.Blocked == 0 {
		t.Errorf("counters %+v", c)
	}
	table.ExitOnly = nil
	set(table)
	if !arrives(ping("100.64.0.2", "100.64.0.1")) || !leaves(ping("100.64.0.1", "100.64.0.2")) {
		t.Error("the peer that talks now doesn't reach the node, or the node it")
	}
}
