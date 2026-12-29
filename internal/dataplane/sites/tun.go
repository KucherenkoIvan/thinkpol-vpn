package sites

import (
	"errors"
	"log/slog"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Kernel sends packets to a direct site's address on to the real one, around the tunnel. What it
// was told runs out by itself unless it is told again.
type Kernel interface {
	// Set has it do so for these alone, and Add for one more; each is in place on return.
	Set(direct map[netip.Addr]netip.Addr) error
	Add(site, real netip.Addr) error
	Close() error
}

type Options struct {
	// Own is in place of Kernel.
	Own    *Own
	Kernel Kernel
	// Renew is how often the kernel, or Own.Passage, is told again.
	Renew time.Duration
	// Reaches is whether this machine has a way around the tunnel to an IPv6 address.
	Reaches func(netip.Addr) bool
	// Hindered is what else keeps direct sites from working on this computer, as
	// [dataplane.SitesProblem] has it, by whether there are any now. Nil is nothing.
	Hindered func(direct bool) string
	Log      *slog.Logger
}

// TUN is a computer's, over the OS's own. Packets to direct sites stay with the kernel, or come
// by Own.TUN: those that come here all the same are refused, or with Own go direct from here, and
// those to an address that means no site are refused.
type TUN struct {
	wgtun.Device
	o      Options
	sites  dns.Sites
	flows  Flows
	direct *Direct
	carry  atomic.Pointer[func(p []byte, chain string)]
	stop   chan struct{}
	done   chan struct{}

	// mu keeps an answer that Address gives, and what the kernel holds, to the same rules.
	mu       sync.Mutex
	ways     Ways
	closed   bool
	failed   error // the kernel's last answer
	hindered string
	network  string // Own.Network's last
}

// refusals are what the stack sends here: resets.
const refusals = 1280

// headroom is what a TUN may want ahead of a packet written to it.
const headroom = 16

func NewTUN(d wgtun.Device, o Options) (*TUN, error) {
	t := &TUN{Device: d, o: o, stop: make(chan struct{}), done: make(chan struct{})}
	stack := ipstack.Options{MTU: refusals, Goes: func(ipstack.Target) bool { return false }, Connections: ipstack.Bound{All: 64, One: 64}}
	if o.Own != nil {
		o.Own.used = map[netip.Addr]time.Time{}
		stack = o.Own.options(func(to ipstack.Target) bool { return t.direct.goes(to) })
	}
	stack.Out = t.toOS
	var err error
	t.direct, err = NewDirect(Ways{}, &t.sites, stack)
	if err != nil {
		return nil, err
	}
	if o.Own != nil {
		go o.Own.take(t.direct, o.Log)
	}
	go t.renew()
	return t, nil
}

func (t *TUN) toOS(p []byte) {
	b := make([]byte, headroom+len(p))
	copy(b[headroom:], p)
	d := t.Device
	if src, _, _ := packet.Addresses(p); t.o.Own != nil && dns.DirectSites().Contains(src) {
		d = t.o.Own.TUN
	}
	_, _ = d.Write([][]byte{b}, headroom)
}

// Own is nil where the kernel has the direct sites, or there are none.
func (t *TUN) Own() *Own {
	if t == nil {
		return nil
	}
	return t.o.Own
}

// Carry makes it a [dataplane.SiteTUN].
func (t *TUN) Carry(by func(p []byte, chain string)) { t.carry.Store(&by) }

func (t *TUN) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	n, err := t.Device.Read(bufs, sizes, offset)
	kept := 0
	for i := range n {
		if t.takes(bufs[i][offset : offset+sizes[i]]) {
			continue
		}
		bufs[kept], bufs[i] = bufs[i], bufs[kept]
		sizes[kept] = sizes[i]
		kept++
	}
	return kept, err
}

func (t *TUN) takes(p []byte) bool {
	way, site, ok := t.flows.Route(t.direct, p)
	if by := t.carry.Load(); site && ok && by != nil {
		(*by)(p, way.Chain)
	}
	return site || !ok
}

func (t *TUN) Write(bufs [][]byte, offset int) (int, error) {
	for _, b := range bufs {
		t.flows.Answer(b[offset:])
	}
	return t.Device.Write(bufs, offset)
}

// Address is the resolver's: what an app gets for a name that a rule by name decides, and
// nothing where it couldn't get there by it. With Own a site whose real address goes direct too
// has that one, at the system's full speed.
func (t *TUN) Address(name string, real netip.Addr) netip.Addr {
	t.mu.Lock()
	defer t.mu.Unlock()
	direct := t.goesDirect(name, real)
	if direct && t.o.Own != nil && t.ways.Direct.Contains(real) {
		return real
	}
	if direct && real.Is6() && !t.o.Reaches(real) {
		return netip.Addr{}
	}
	site := t.sites.Address(name, real)
	switch {
	case !direct:
	case t.o.Own != nil && real.Is4():
		return dns.DirectSite(site)
	case t.o.Own == nil && t.tell(t.o.Kernel.Add(site, real)) != nil:
		return netip.Addr{}
	}
	return site
}

func (t *TUN) goesDirect(name string, real netip.Addr) bool {
	return t.ways.Site != nil && t.ways.Site(name, real) == netmap.Direct
}

// Change has the rules hold for every connection that opens once it returns. An error means
// that a site may still go direct, until the kernel's entries run out.
func (t *TUN) Change(w Ways) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ways = w
	t.direct.Change(w)
	t.flows.Change(w)
	return t.set()
}

// set holds mu.
func (t *TUN) set() error {
	if t.closed {
		return nil
	}
	direct := map[netip.Addr]netip.Addr{}
	t.sites.Each(func(name string, site, real netip.Addr) {
		if t.goesDirect(name, real) {
			direct[site] = real
		}
	})
	if t.o.Hindered != nil {
		t.hindered = t.o.Hindered(len(direct) > 0)
	}
	if t.o.Own != nil {
		if now := t.o.Own.Network(); now != "" && now != t.network {
			t.network = now
			t.direct.EndAll()
		}
		t.direct.Recheck() // which says what is in use
		return t.tell(t.o.Own.open(netip.Addr{}))
	}
	return t.tell(t.o.Kernel.Set(direct))
}

// tell holds mu.
func (t *TUN) tell(err error) error {
	if (err == nil) != (t.failed == nil) {
		if err != nil {
			t.o.Log.Warn("direct sites: the system doesn't take their addresses, retrying", "err", err)
		} else {
			t.o.Log.Info("direct sites: the system takes their addresses again")
		}
	}
	t.failed = err
	return err
}

// Problem is what keeps direct sites from working, as [dataplane.SitesProblem] has it.
func (t *TUN) Problem() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.failed != nil {
		return "refused"
	}
	return t.hindered
}

func (t *TUN) renew() {
	defer close(t.done)
	tick := time.NewTicker(t.o.Renew)
	defer tick.Stop()
	for {
		select {
		case <-t.stop:
			return
		case <-tick.C:
			t.mu.Lock()
			_ = t.set()
			t.mu.Unlock()
		}
	}
}

func (t *TUN) Close() error {
	t.mu.Lock()
	closed := t.closed
	t.closed = true
	t.mu.Unlock()
	if closed {
		return nil
	}
	close(t.stop)
	<-t.done
	t.direct.Close()
	if t.o.Own != nil {
		return errors.Join(t.o.Own.close(), t.Device.Close())
	}
	return errors.Join(t.o.Kernel.Close(), t.Device.Close())
}
