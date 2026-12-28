package android

import (
	"errors"
	"net/netip"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type device = wgtun.Device

// vpnTUN is one VPN's. A packet that was read of it is judged by its own flows and direct,
// though another has replaced it by then.
type vpnTUN struct {
	device
	flows  *flows // nil where the VPN is for every app
	direct *direct
}

// Close is after another has replaced it, if one has: apps' connections outlive a VPN, and
// hear of their end by the TUN there is now.
func (d *vpnTUN) Close() error {
	d.direct.close()
	return d.device.Close()
}

// tun is a node's TUN over whichever Android has now, or none yet. It hands the node's own
// stack what is for it: what the phone sends to [Resolver], and what a peer answers.
type tun struct {
	take func(packet []byte)
	own  func(netip.Addr) bool
	// sites are kept from one VPN to the next.
	sites siteFlows
	// way is where the packet goes that Read has just returned, if site.
	way  netmap.Action
	site bool

	now atomic.Pointer[vpnTUN]
	// queue has the stack's packets for the overlay. A read that waits for the phone is
	// woken for them by its deadline, and before the first swap by wake.
	queue  chan []byte
	wake   chan struct{}
	events chan wgtun.Event

	mu     sync.Mutex
	closed chan struct{}
}

func newTUN(take func([]byte), own func(netip.Addr) bool) *tun {
	return &tun{take: take, own: own, queue: make(chan []byte, 256), wake: make(chan struct{}, 1), events: make(chan wgtun.Event), closed: make(chan struct{})}
}

func (t *tun) File() *os.File             { return nil }
func (t *tun) MTU() (int, error)          { return MTU, nil }
func (t *tun) Name() (string, error)      { return "android", nil }
func (t *tun) Events() <-chan wgtun.Event { return t.events }
func (t *tun) BatchSize() int             { return 1 }

// Way makes the TUN a [dataplane.SiteTUN].
func (t *tun) Way() (netmap.Action, bool) { return t.way, t.site }

func (t *tun) isClosed() bool {
	select {
	case <-t.closed:
		return true
	default:
		return false
	}
}

// swap closes the TUN before d, whose VPN Android has replaced by now.
func (t *tun) swap(d *vpnTUN) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.isClosed() {
		_ = d.Close()
		return
	}
	if old := t.now.Swap(d); old != nil {
		_ = old.Close()
	}
	t.wakeUp()
}

func (t *tun) wakeUp() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

func (t *tun) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.isClosed() {
		return nil
	}
	close(t.closed)
	close(t.events)
	t.wakeUp()
	if d := t.now.Load(); d != nil {
		return d.Close()
	}
	return nil
}

func (t *tun) send(packet []byte) {
	if src, _, ok := addresses(packet); ok && src == Resolver {
		_ = t.toPhone([][]byte{packet}, 0)
		return
	}
	select {
	case t.queue <- slices.Clone(packet):
	default: // as a full network does
	}
	if d := t.now.Load(); d != nil {
		_ = d.File().SetReadDeadline(time.Now())
	} else {
		t.wakeUp()
	}
}

func (t *tun) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	for {
		select {
		case <-t.closed:
			return 0, os.ErrClosed
		case p := <-t.queue:
			sizes[0], t.site = copy(bufs[0][offset:], p), false
			return 1, nil
		default:
		}
		d := t.now.Load()
		if d == nil {
			<-t.wake
			continue
		}
		n, err := d.Read(bufs, sizes, offset)
		switch {
		case errors.Is(err, os.ErrDeadlineExceeded):
			_ = d.File().SetReadDeadline(time.Time{})
			continue
		case err != nil && t.now.Load() != d:
			continue
		case err != nil || n == 0:
			return n, err
		}
		p := bufs[0][offset : offset+sizes[0]]
		if d.flows != nil && !d.flows.pass(p) {
			continue
		}
		_, dst, _ := addresses(p)
		if dst == Resolver {
			t.take(p)
			continue
		}
		var ok bool
		if t.way, t.site, ok = t.sites.route(d.direct, p); ok {
			return n, nil
		}
	}
}

func (t *tun) Write(bufs [][]byte, offset int) (int, error) {
	out := make([][]byte, 0, len(bufs))
	for _, b := range bufs {
		if t.forStack(b[offset:]) {
			t.take(b[offset:])
		} else {
			t.sites.answer(b[offset:])
			out = append(out, b)
		}
	}
	if err := t.toPhone(out, offset); err != nil {
		return 0, err
	}
	return len(bufs), nil
}

func (t *tun) toPhone(packets [][]byte, offset int) error {
	for len(packets) > 0 {
		d := t.now.Load()
		if d == nil {
			break // nobody on the phone has asked for it
		}
		if _, err := d.Write(packets, offset); err != nil && t.now.Load() == d {
			return err
		} else if err == nil {
			break
		}
	}
	return nil
}

// forStack is whether the packet from the overlay is for the node and not for an app: an
// answer to what the node asks peers, or somebody asking the node for a list.
func (t *tun) forStack(p []byte) bool {
	f, _, ok := flowOf(p)
	if !ok {
		return false
	}
	from, to, isTCP := f.from.Port(), f.to.Port(), f.protocol == tcpProtocol
	asked := (from == dns.Port || isTCP && from == blobs.Port) && to >= firstPort && to <= lastPort
	return (asked || isTCP && to == blobs.Port) && t.own(f.to.Addr())
}

func addresses(p []byte) (src, dst netip.Addr, ok bool) {
	switch {
	case len(p) >= 20 && p[0]>>4 == 4:
		return netip.AddrFrom4([4]byte(p[12:16])), netip.AddrFrom4([4]byte(p[16:20])), true
	case len(p) >= 40 && p[0]>>4 == 6:
		return netip.AddrFrom16([16]byte(p[8:24])), netip.AddrFrom16([16]byte(p[24:40])), true
	}
	return netip.Addr{}, netip.Addr{}, false
}
