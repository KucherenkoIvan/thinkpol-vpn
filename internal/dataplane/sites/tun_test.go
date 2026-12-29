//go:build !windows

package sites

import (
	"bytes"
	"errors"
	"log/slog"
	"maps"
	"net/netip"
	"testing"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// osTUN gives batch to the first read.
type osTUN struct {
	wgtun.Device
	batch [][]byte
	got   chan []byte
}

func (d *osTUN) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	for i, p := range d.batch {
		sizes[i] = copy(bufs[i][offset:], p)
	}
	return len(d.batch), nil
}

func (d *osTUN) Write(bufs [][]byte, offset int) (int, error) {
	for _, b := range bufs {
		d.got <- bytes.Clone(b[offset:])
	}
	return len(bufs), nil
}

func (d *osTUN) Close() error { return nil }

type fakeKernel struct {
	has map[netip.Addr]netip.Addr
	err error
}

func (k *fakeKernel) Set(direct map[netip.Addr]netip.Addr) error {
	if k.err == nil {
		k.has = maps.Clone(direct)
	}
	return k.err
}

func (k *fakeKernel) Add(site, real netip.Addr) error {
	if k.err == nil {
		k.has[site] = real
	}
	return k.err
}

func (k *fakeKernel) Close() error { k.has = nil; return nil }

func newTestTUN(t *testing.T, r rules) (*TUN, *osTUN, *fakeKernel) {
	t.Helper()
	d, k := &osTUN{got: make(chan []byte, 10)}, &fakeKernel{has: map[netip.Addr]netip.Addr{}}
	s, err := NewTUN(d, Options{Kernel: k, Renew: 10 * time.Second, Log: slog.New(slog.DiscardHandler),
		Reaches: func(a netip.Addr) bool { return a == netip.MustParseAddr("2001:db8::1") }, Answered: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Change(Ways{Site: r.way}); err != nil {
		t.Fatal(err)
	}
	return s, d, k
}

// The router gets what isn't for a site, the exit of its chain what is for a site there, with the
// real address, and nobody the rest.
func TestABatchIsSorted(t *testing.T) {
	s, d, _ := newTestTUN(t, rules{"direct.example": netmap.Direct, "tunnel.example": nl})
	in, direct := s.Address("tunnel.example", netip.MustParseAddr("192.0.2.1")), s.Address("direct.example", netip.MustParseAddr("192.0.2.1"))
	const from = "100.64.0.7:40000"
	to := func(a netip.Addr) string { return netip.AddrPortFrom(a, 443).String() }
	one, two := datagram(from, "198.51.100.1:9"), datagram(from, "198.51.100.2:9")
	d.batch = [][]byte{datagram(from, to(in)), one, segment(from, to(direct), ipstack.SYN), datagram(from, to(direct)), datagram(from, "240.0.0.9:443"), two}
	var carried [][]byte
	s.Carry(func(p []byte, chain string) {
		if chain != "nl" {
			t.Errorf("one goes to the exit of %q", chain)
		}
		carried = append(carried, bytes.Clone(p))
	})
	bufs, sizes := make([][]byte, 128), make([]int, 128)
	for i := range bufs {
		bufs[i] = make([]byte, 2000)
	}
	n, err := s.Read(bufs, sizes, 16)
	if err != nil || n != 2 || !bytes.Equal(bufs[0][16:16+sizes[0]], one) || !bytes.Equal(bufs[1][16:16+sizes[1]], two) {
		t.Errorf("the router reads %d: %v", n, err)
	}
	if len(carried) != 1 || !bytes.Equal(carried[0], datagram(from, "192.0.2.1:443")) {
		t.Fatalf("carried: %x", carried)
	}
	reset := <-d.got
	if src, dst, _ := ipstack.Addresses(reset); src != direct || dst != own4 || reset[ipstack.HeadOf(reset)+13]&4 == 0 {
		t.Errorf("no reset for the direct site's connection but %x", reset)
	}
	b := append(make([]byte, 16), datagram("192.0.2.1:443", from)...)
	if _, err := s.Write([][]byte{b}, 16); err != nil {
		t.Fatal(err)
	}
	if answer := <-d.got; !bytes.Equal(answer, datagram(to(in), from)) {
		t.Errorf("the answer comes as %x", answer)
	}
}

// Whoever gets a direct site's address can use it at once, and nobody gets one of no use.
func TestTheKernelKnowsAnAddressBeforeAnybodyElse(t *testing.T) {
	s, _, k := newTestTUN(t, rules{"direct.example": netmap.Direct, "tunnel.example": nl})
	for _, real := range []string{"192.0.2.1", "192.0.2.2", "2001:db8::1"} {
		at := netip.MustParseAddr(real)
		if site := s.Address("direct.example", at); !site.IsValid() || k.has[site] != at {
			t.Errorf("%s: %v, and the kernel has %v", real, site, k.has)
		}
	}
	if a := s.Address("direct.example", netip.MustParseAddr("2001:db8::2")); a.IsValid() {
		t.Errorf("%v for one that this machine has no way to", a)
	}
	if a := s.Address("tunnel.example", netip.MustParseAddr("2001:db8::2")); !a.IsValid() || k.has[a].IsValid() {
		t.Errorf("%v for a site in the tunnel, and the kernel has %v", a, k.has)
	}
	k.err = errors.New("no")
	if a := s.Address("other.example", netip.MustParseAddr("192.0.2.1")); !a.IsValid() || s.Problem() != "" {
		t.Errorf("a blocked site needs the kernel: %v, %q", a, s.Problem())
	}
	if a := s.Address("direct.example", netip.MustParseAddr("192.0.2.3")); a.IsValid() || s.Problem() != "refused" {
		t.Errorf("%v though the kernel doesn't know it, %q", a, s.Problem())
	}
}

func TestTheKernelIsToldOfAChange(t *testing.T) {
	s, _, k := newTestTUN(t, rules{"a.example": netmap.Direct, "b.example": netmap.Direct})
	at := netip.MustParseAddr("192.0.2.1")
	a, b := s.Address("a.example", at), s.Address("b.example", at)
	if err := s.Change(Ways{Site: rules{"a.example": nl, "b.example": netmap.Direct}.way}); err != nil {
		t.Fatal(err)
	}
	if k.has[a].IsValid() || k.has[b] != at {
		t.Errorf("after a change the kernel has %v", k.has)
	}
	k.err = errors.New("no")
	if s.Change(Ways{}) == nil {
		t.Error("a change that the kernel refuses is no error")
	}
}

// renewed is told, and tells what.
type renewed struct {
	fakeKernel
	told chan map[netip.Addr]netip.Addr
}

func (k *renewed) Set(direct map[netip.Addr]netip.Addr) error {
	select {
	case k.told <- direct:
	default:
	}
	return nil
}

// On the real clock: the stack's goroutines don't let a bubble's go by.
func TestTheKernelIsToldAgain(t *testing.T) {
	k := &renewed{fakeKernel: fakeKernel{has: map[netip.Addr]netip.Addr{}}, told: make(chan map[netip.Addr]netip.Addr)}
	s, err := NewTUN(&osTUN{}, Options{Kernel: k, Renew: time.Millisecond, Log: slog.New(slog.DiscardHandler), Answered: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Change(Ways{Site: rules{"a.example": netmap.Direct}.way}); err != nil {
		t.Fatal(err)
	}
	at := netip.MustParseAddr("192.0.2.1")
	site := s.Address("a.example", at)
	for range 2 {
		<-k.told // one may have been on its way before the address was
	}
	if direct := <-k.told; direct[site] != at {
		t.Errorf("told %v", direct)
	}
}
