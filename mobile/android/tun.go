package android

import (
	"encoding/binary"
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
)

type device = wgtun.Device

// tun is a node's TUN over whichever Android has now, or none yet. It hands the node's own
// stack what is for it: what the phone sends to [Resolver], and what a peer answers.
type tun struct {
	take func(packet []byte)
	own  func(netip.Addr) bool

	now atomic.Pointer[device]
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

func (t *tun) isClosed() bool {
	select {
	case <-t.closed:
		return true
	default:
		return false
	}
}

// swap closes the TUN before d, whose VPN Android has replaced by now.
func (t *tun) swap(d device) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.isClosed() {
		_ = d.Close()
		return
	}
	if old := t.now.Swap(&d); old != nil {
		_ = (*old).Close()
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
		return (*d).Close()
	}
	return nil
}

func (t *tun) send(packet []byte) {
	if src, _, ok := addresses(packet); ok && src == Resolver {
		_, _ = t.Write([][]byte{slices.Clone(packet)}, 0)
		return
	}
	select {
	case t.queue <- slices.Clone(packet):
	default: // as a full network does
	}
	if d := t.now.Load(); d != nil {
		_ = (*d).File().SetReadDeadline(time.Now())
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
			sizes[0] = copy(bufs[0][offset:], p)
			return 1, nil
		default:
		}
		d := t.now.Load()
		if d == nil {
			<-t.wake
			continue
		}
		n, err := (*d).Read(bufs, sizes, offset)
		switch {
		case errors.Is(err, os.ErrDeadlineExceeded):
			_ = (*d).File().SetReadDeadline(time.Time{})
			continue
		case err != nil && t.now.Load() != d:
			continue
		case err != nil || n == 0:
			return n, err
		}
		if _, dst, ok := addresses(bufs[0][offset : offset+sizes[0]]); ok && dst == Resolver {
			t.take(bufs[0][offset : offset+sizes[0]])
			continue
		}
		return n, nil
	}
}

func (t *tun) Write(bufs [][]byte, offset int) (int, error) {
	out := make([][]byte, 0, len(bufs))
	for _, b := range bufs {
		if t.forStack(b[offset:]) {
			t.take(b[offset:])
		} else {
			out = append(out, b)
		}
	}
	for len(out) > 0 {
		d := t.now.Load()
		if d == nil {
			break // nobody on the phone has asked for it
		}
		if _, err := (*d).Write(out, offset); err != nil && t.now.Load() == d {
			return 0, err
		} else if err == nil {
			break
		}
	}
	return len(bufs), nil
}

// forStack is whether the packet from the overlay is for the node and not for an app: an
// answer to what the node asks peers, or somebody asking the node for a list. The resolver's
// answers are the phone's, whose ports may be the stack's too.
func (t *tun) forStack(p []byte) bool {
	src, dst, ok := addresses(p)
	if !ok || src == Resolver {
		return false
	}
	head, proto := 40, p[6]
	if dst.Is4() {
		head, proto = int(p[0]&15)*4, p[9]
		if binary.BigEndian.Uint16(p[6:])&0x3fff != 0 {
			return false // a fragment, which neither protocol makes
		}
	}
	if proto != 6 && proto != 17 || len(p) < head+4 {
		return false
	}
	from, to := binary.BigEndian.Uint16(p[head:]), binary.BigEndian.Uint16(p[head+2:])
	asked := (from == dns.Port || proto == 6 && from == blobs.Port) && to >= firstPort && to <= lastPort
	return (asked || proto == 6 && to == blobs.Port) && t.own(dst)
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
