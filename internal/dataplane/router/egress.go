package router

import (
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
)

const egressBatch = 32

// Egress is the virtual TUN of one WireGuard device, which owns it and
// closes it.
type Egress struct {
	r     *Router
	name  string
	queue chan *[]byte
	mtu   atomic.Int32
	pool  sync.Pool

	emu    sync.Mutex // events against Close
	events chan tun.Event
	closed chan struct{}
	isDone atomic.Bool
	once   sync.Once

	routed, delivered, forwarded, notLocal, queueFull, tooLarge atomic.Uint64
}

var _ tun.Device = (*Egress)(nil)

type EgressStatus struct {
	Name      string
	MTU       int
	Queued    int
	Routed    uint64
	Delivered uint64 // a failed write counts none
	Forwarded uint64 // for the internet: of Delivered, or the outlet's
	NotLocal  uint64 // neither the node's own address nor, forwarding, the internet's
	QueueFull uint64
	TooLarge  uint64 // dropped: longer than the device's buffer
}

// NewEgress adds an egress; name is unique among the router's egresses.
func (r *Router) NewEgress(name string, mtu int) (*Egress, error) {
	if mtu <= 0 || mtu > MaxPacket {
		return nil, fmt.Errorf("router: egress %q: MTU %d out of range (1 to %d)", name, mtu, MaxPacket)
	}
	e := &Egress{
		r:      r,
		name:   name,
		queue:  make(chan *[]byte, QueueLen),
		events: make(chan tun.Event, 1),
		closed: make(chan struct{}),
	}
	e.mtu.Store(int32(mtu))
	e.pool.New = func() any {
		b := make([]byte, 0, e.mtu.Load())
		return &b
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, ErrClosed
	}
	for other := range r.egresses {
		if other.name == name {
			return nil, fmt.Errorf("router: egress %q exists", name)
		}
	}
	r.egresses[e] = struct{}{}
	return e, nil
}

func (e *Egress) SetMTU(mtu int) error {
	if mtu <= 0 || mtu > MaxPacket {
		return fmt.Errorf("router: egress %q: MTU %d out of range (1 to %d)", e.name, mtu, MaxPacket)
	}
	if int(e.mtu.Swap(int32(mtu))) == mtu {
		return nil
	}
	e.emu.Lock()
	defer e.emu.Unlock()
	select {
	case <-e.closed:
		return ErrClosed
	default:
	}
	select {
	case e.events <- tun.EventMTUUpdate:
	default: // one pending event is enough: the device reads MTU() then
	}
	return nil
}

func (e *Egress) Status() EgressStatus {
	return EgressStatus{
		Name:      e.name,
		MTU:       int(e.mtu.Load()),
		Queued:    len(e.queue),
		Routed:    e.routed.Load(),
		Delivered: e.delivered.Load(),
		Forwarded: e.forwarded.Load(),
		NotLocal:  e.notLocal.Load(),
		QueueFull: e.queueFull.Load(),
		TooLarge:  e.tooLarge.Load(),
	}
}

func (e *Egress) enqueue(p []byte) {
	if e.isDone.Load() {
		// Closed after the table was read: as if it had no route.
		e.r.c.noRoute.Add(1)
		return
	}
	b := e.pool.Get().(*[]byte)
	*b = append((*b)[:0], p...)
	select {
	case e.queue <- b:
		e.routed.Add(1)
		e.r.c.routed.Add(1)
	default:
		e.pool.Put(b)
		e.queueFull.Add(1)
		e.r.c.queueFull.Add(1)
	}
}

// wait enqueues once there is room.
func (e *Egress) wait(p []byte) {
	b := e.pool.Get().(*[]byte)
	*b = append((*b)[:0], p...)
	select {
	case e.queue <- b:
		e.routed.Add(1)
		e.r.c.routed.Add(1)
	case <-e.closed:
	}
}

func (e *Egress) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	var first *[]byte
	select {
	case first = <-e.queue:
	case <-e.closed:
		return 0, os.ErrClosed
	}
	n := 0
	for p := first; ; {
		if len(*p) > len(bufs[n])-offset {
			e.tooLarge.Add(1)
			e.r.c.tooLarge.Add(1)
		} else {
			sizes[n] = copy(bufs[n][offset:], *p)
			n++
		}
		e.pool.Put(p)
		if n == len(bufs) {
			return n, nil
		}
		select {
		case p = <-e.queue:
		default:
			return n, nil
		}
	}
}

// Write reports every packet as written, those it dropped (NotLocal) too.
func (e *Egress) Write(bufs [][]byte, offset int) (int, error) {
	if e.isDone.Load() {
		return 0, os.ErrClosed
	}
	c := e.r.table.Load()
	out := bufs
	if c.outlet != nil {
		out = e.letOut(bufs, offset, c)
	}
	if copied := func(b []byte) bool { return c.copied(b[offset:]) }; slices.ContainsFunc(out, copied) {
		var rest [][]byte
		for _, b := range out {
			if copied(b) {
				e.r.hear(c, b, offset)
			} else {
				rest = append(rest, b)
			}
		}
		out = rest
	}
	for i, b := range out {
		if !c.delivers(e, b[offset:]) {
			out = e.keepDelivered(out[:i], out[i:], offset, c)
			break
		}
	}
	if len(out) == 0 {
		return len(bufs), nil
	}
	// Counted before the write: a TUN with offloads coalesces the packets
	// in place.
	var fwd uint64
	if c.forward[e] {
		for _, b := range out {
			if _, dst, ok := packet.Addresses(b[offset:]); ok && !c.local[dst] {
				fwd++
			}
		}
	}
	// Linux's TUN reports a write in bytes, not packets, and a failed one
	// doesn't say which packets it took: a failed write counts none.
	n, err := e.r.tun.Write(out, offset)
	if err != nil {
		return n, err
	}
	e.delivered.Add(uint64(len(out)))
	e.r.c.delivered.Add(uint64(len(out)))
	e.forwarded.Add(fwd)
	e.r.c.forwarded.Add(fwd)
	return len(bufs), nil
}

// letOut returns what isn't the outlet's.
func (e *Egress) letOut(bufs [][]byte, offset int, c *compiled) (rest [][]byte) {
	var out [][]byte
	for _, b := range bufs {
		if c.leaves(e, b[offset:]) {
			out = append(out, b)
		} else {
			rest = append(rest, b)
		}
	}
	if len(out) > 0 {
		c.outlet(out, offset)
		e.forwarded.Add(uint64(len(out)))
		e.r.c.forwarded.Add(uint64(len(out)))
	}
	return rest
}

func (e *Egress) keepDelivered(kept, rest [][]byte, offset int, c *compiled) [][]byte {
	out := make([][]byte, len(kept), len(kept)+len(rest))
	copy(out, kept)
	for _, b := range rest {
		if c.delivers(e, b[offset:]) {
			out = append(out, b)
			continue
		}
		e.notLocal.Add(1)
		e.r.c.notLocal.Add(1)
	}
	return out
}

func (e *Egress) MTU() (int, error) { return int(e.mtu.Load()), nil }

func (e *Egress) Name() (string, error) { return e.name, nil }

func (e *Egress) Events() <-chan tun.Event { return e.events }

func (e *Egress) File() *os.File { return nil }

func (e *Egress) BatchSize() int { return egressBatch }

func (e *Egress) Close() error {
	e.once.Do(func() {
		e.isDone.Store(true)
		e.emu.Lock()
		close(e.closed)
		close(e.events)
		e.emu.Unlock()
		e.r.mu.Lock()
		delete(e.r.egresses, e)
		e.r.mu.Unlock()
		for {
			select {
			case p := <-e.queue:
				e.pool.Put(p)
			default:
				return
			}
		}
	})
	return nil
}
