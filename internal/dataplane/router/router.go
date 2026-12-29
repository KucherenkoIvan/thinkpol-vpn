package router

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/checksum"
)

// MaxPacket bounds packets read from the TUN and egress MTUs. The overlay's
// MTU is always below it: a WireGuard message is at most
// path.MaxMessageSize, less WireGuard's own 32 bytes.
const MaxPacket = 8192

// readOffset is headroom: Linux TUNs with offloads put a virtio header there.
const readOffset = 16

const QueueLen = 512

var ErrClosed = errors.New("router: closed")

// Router moves packets between the TUN and the egresses' WireGuard
// devices. Its methods are safe for concurrent use.
type Router struct {
	tun   tun.Device
	table atomic.Pointer[compiled]

	mu       sync.Mutex
	egresses map[*Egress]struct{}
	closed   bool

	stop chan struct{}
	done chan struct{} // closed when the read loop exits
	// Signalled, coalesced.
	linkUp   chan struct{}
	linkDown atomic.Bool

	c counters
}

type Counters struct {
	Routed     uint64
	Delivered  uint64 // a failed write counts none
	Forwarded  uint64 // for the internet: of Delivered (Table.Forward), or given to Table.Outlet
	NotLocal   uint64 // decrypted for a destination not the node's own, or not the peer's (Table.ExitOnly)
	NoRoute    uint64 // no route, an overlay address no peer has, or a closed egress
	Blocked    uint64 // routed by a route without an egress, or for a peer of Table.ExitOnly
	Direct     uint64 // routed by a Direct route
	Malformed  uint64
	TooLarge   uint64 // longer than MaxPacket, or than the WireGuard device's buffer
	QueueFull  uint64
	ReadErrors uint64
	Reflected  uint64 // see Table.ReflectLocal
	// ReflectFailed: the TUN failed the write of a reflected packet.
	ReflectFailed uint64
	// ForeignSource: from the TUN with a source no peer accepts from this
	// node: IPv6 link-local (the OS's own neighbour and multicast traffic), or,
	// with Table.LocalSourcesOnly, any but a Local address.
	ForeignSource uint64
}

type counters struct {
	routed, delivered, forwarded, notLocal, noRoute, blocked, direct, malformed, tooLarge, queueFull, readErrors atomic.Uint64
	reflected, reflectFailed, foreignSource                                                                      atomic.Uint64
}

// New starts a router with an empty table, which drops every packet. The
// router owns t and closes it on Close.
func New(t tun.Device) *Router {
	r := &Router{
		tun:      t,
		egresses: make(map[*Egress]struct{}),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
		linkUp:   make(chan struct{}, 1),
	}
	r.table.Store(&compiled{})
	go r.read()
	go func() {
		// A TUN blocks its own goroutines when nobody takes its events.
		for ev := range t.Events() {
			if ev&tun.EventDown != 0 {
				r.linkDown.Store(true)
			}
			if ev&tun.EventUp != 0 {
				r.linkDown.Store(false)
				select {
				case r.linkUp <- struct{}{}:
				default:
				}
			}
		}
	}()
	return r
}

// LinkUp is signalled, coalesced, on tun.EventUp. Linux's TUN also reports
// it on later changes of a running link (its MTU, say), so it says "check
// the interface", not "it was down".
func (r *Router) LinkUp() <-chan struct{} { return r.linkUp }

// LinkDown reports whether the TUN's last link report was down. Linux's TUN
// may report a quick bounce as up alone, and a link that stays down only
// within a second.
func (r *Router) LinkDown() bool { return r.linkDown.Load() }

// SetTable leaves packets already queued on an egress there. On an error the
// old table stays.
func (r *Router) SetTable(t Table) error {
	c, err := r.compile(t)
	if err != nil {
		return err
	}
	r.table.Store(c)
	return nil
}

func (r *Router) Counters() Counters {
	return Counters{
		Routed:     r.c.routed.Load(),
		Delivered:  r.c.delivered.Load(),
		Forwarded:  r.c.forwarded.Load(),
		NotLocal:   r.c.notLocal.Load(),
		NoRoute:    r.c.noRoute.Load(),
		Blocked:    r.c.blocked.Load(),
		Direct:     r.c.direct.Load(),
		Malformed:  r.c.malformed.Load(),
		TooLarge:   r.c.tooLarge.Load(),
		QueueFull:  r.c.queueFull.Load(),
		ReadErrors: r.c.readErrors.Load(),
		Reflected:  r.c.reflected.Load(),

		ReflectFailed: r.c.reflectFailed.Load(),
		ForeignSource: r.c.foreignSource.Load(),
	}
}

func (r *Router) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		<-r.done
		return nil
	}
	r.closed = true
	close(r.stop)
	egresses := make([]*Egress, 0, len(r.egresses))
	for e := range r.egresses {
		egresses = append(egresses, e)
	}
	r.mu.Unlock()

	err := r.tun.Close()
	for _, e := range egresses {
		_ = e.Close()
	}
	<-r.done
	return err
}

func (r *Router) read() {
	defer close(r.done)
	batch := max(r.tun.BatchSize(), 1)
	bufs := make([][]byte, batch)
	sizes := make([]int, batch)
	for i := range bufs {
		bufs[i] = make([]byte, readOffset+MaxPacket)
	}
	failures := 0
	for {
		n, err := r.tun.Read(bufs, sizes, readOffset)
		for i := range n {
			r.route(bufs[i][:readOffset+sizes[i]])
		}
		if err == nil {
			failures = 0
			continue
		}
		select {
		case <-r.stop:
			return
		default:
		}
		if errors.Is(err, os.ErrClosed) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) {
			return
		}
		r.c.readErrors.Add(1)
		if errors.Is(err, tun.ErrTooManySegments) {
			continue
		}
		failures = min(failures+1, 8)
		select {
		case <-r.stop:
			return
		case <-time.After(time.Millisecond << failures):
		}
	}
}

func (r *Router) route(buf []byte) {
	p := buf[readOffset:]
	src, dst, ok := addresses(p)
	if !ok {
		r.c.malformed.Add(1)
		return
	}
	c := r.table.Load()
	if !c.sendsFrom(src) {
		r.c.foreignSource.Add(1)
		return
	}
	// Both ends local: the OS talking to itself. Anything else for a
	// local address (a source injected on the TUN, a peer's address) is
	// never delivered as if WireGuard had authenticated it.
	if c.reflect && c.local[dst] && c.local[src] {
		// One packet at a time: a TUN with offloads may coalesce a batch
		// in place, and these are rare.
		checksum.Fix(p)
		if _, err := r.tun.Write([][]byte{buf}, readOffset); err != nil {
			r.c.reflectFailed.Add(1)
		} else {
			r.c.reflected.Add(1)
		}
		return
	}
	if c.keepsApart(src, dst, p) {
		r.c.blocked.Add(1)
		return
	}
	e, ok := c.classify(dst)
	r.send(p, e, ok)
}

// Send takes a packet of this machine's that goes by one of Table.Named, whatever routes its
// destination has; without that one it is blocked. The packet stays the caller's.
func (r *Router) Send(p []byte, name string) {
	c := r.table.Load()
	src, dst, ok := addresses(p)
	switch _, inOverlay := c.overlay.lookup(dst.Unmap()); {
	case !ok:
		r.c.malformed.Add(1)
	case !c.sendsFrom(src):
		r.c.foreignSource.Add(1)
	case inOverlay:
		r.c.noRoute.Add(1)
	default:
		r.send(p, c.named[name], true)
	}
}

func (r *Router) send(p []byte, e *Egress, ok bool) {
	switch {
	case !ok:
		r.c.noRoute.Add(1)
	case e == nil:
		r.c.blocked.Add(1)
	case e == direct:
		r.c.direct.Add(1)
	case len(p) > MaxPacket:
		r.c.tooLarge.Add(1)
	default:
		e.enqueue(p)
	}
}

// Answer takes a packet of the outlet's, a stranger's as far as the router knows: it goes to
// a peer or nowhere, and comes from the internet or the exit's resolver. It waits for room.
func (r *Router) Answer(p []byte) {
	c := r.table.Load()
	src, dst, ok := addresses(p)
	if c.outlet == nil || !ok || len(p) > MaxPacket {
		r.c.malformed.Add(1)
		return
	}
	_, inOverlay := c.overlay.lookup(src.Unmap())
	if inOverlay && (!c.local[src] || portAt(p, 0) != dnsPort) {
		r.c.foreignSource.Add(1)
		return
	}
	if e, ok := c.peers.lookup(dst); ok && e != nil && e != direct {
		e.wait(p)
	} else {
		r.c.noRoute.Add(1)
	}
}

func (r *Router) Egresses() []EgressStatus {
	r.mu.Lock()
	out := make([]EgressStatus, 0, len(r.egresses))
	for e := range r.egresses {
		out = append(out, e.Status())
	}
	r.mu.Unlock()
	slices.SortFunc(out, func(a, b EgressStatus) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func addresses(p []byte) (src, dst netip.Addr, ok bool) {
	if len(p) == 0 {
		return src, dst, false
	}
	switch p[0] >> 4 {
	case 4:
		if len(p) >= 20 {
			return netip.AddrFrom4([4]byte(p[12:16])), netip.AddrFrom4([4]byte(p[16:20])), true
		}
	case 6:
		if len(p) >= 40 {
			return netip.AddrFrom16([16]byte(p[8:24])), netip.AddrFrom16([16]byte(p[24:40])), true
		}
	}
	return src, dst, false
}

func destination(p []byte) (netip.Addr, bool) {
	if len(p) == 0 {
		return netip.Addr{}, false
	}
	switch p[0] >> 4 {
	case 4:
		if len(p) >= 20 {
			return netip.AddrFrom4([4]byte(p[16:20])), true
		}
	case 6:
		if len(p) >= 40 {
			return netip.AddrFrom16([16]byte(p[24:40])), true
		}
	}
	return netip.Addr{}, false
}
