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
	Kernel Kernel
	// Renew is how often the kernel is told again.
	Renew time.Duration
	// Reaches is whether this machine has a way around the tunnel to an IPv6 address.
	Reaches func(netip.Addr) bool
	// Answered is whether what a direct site answers gets here.
	Answered func() bool
	Log      *slog.Logger
}

// TUN is a computer's, over the OS's own. Packets to direct sites stay with the kernel: those
// that come here all the same are refused, as are those to an address that means no site.
type TUN struct {
	wgtun.Device
	o      Options
	sites  dns.Sites
	flows  Flows
	direct *Direct
	carry  atomic.Pointer[func(packet []byte, chain string)]
	stop   chan struct{}
	done   chan struct{}

	// mu keeps an answer that Address gives, and what the kernel holds, to the same rules.
	mu     sync.Mutex
	ways   Ways
	closed bool
	failed error // the kernel's last answer
	// unanswered is Options.Answered's, while a site goes direct.
	unanswered bool
}

// refusals are what the stack sends here: resets.
const refusals = 1280

// headroom is what a TUN may want ahead of a packet written to it.
const headroom = 16

func NewTUN(d wgtun.Device, o Options) (*TUN, error) {
	t := &TUN{Device: d, o: o, stop: make(chan struct{}), done: make(chan struct{})}
	var err error
	t.direct, err = NewDirect(Ways{}, &t.sites, ipstack.Options{MTU: refusals, Out: t.toOS, Goes: func(ipstack.Target) bool { return false }, Connections: ipstack.Bound{All: 64, One: 64}})
	if err != nil {
		return nil, err
	}
	go t.renew()
	return t, nil
}

func (t *TUN) toOS(p []byte) {
	b := make([]byte, headroom+len(p))
	copy(b[headroom:], p)
	_, _ = t.Device.Write([][]byte{b}, headroom)
}

// Carry makes it a [dataplane.SiteTUN].
func (t *TUN) Carry(by func(packet []byte, chain string)) { t.carry.Store(&by) }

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
// nothing where it couldn't get there by it.
func (t *TUN) Address(name string, real netip.Addr) netip.Addr {
	t.mu.Lock()
	defer t.mu.Unlock()
	direct := t.goesDirect(name, real)
	if direct && real.Is6() && !t.o.Reaches(real) {
		return netip.Addr{}
	}
	site := t.sites.Address(name, real)
	if direct && t.tell(t.o.Kernel.Add(site, real)) != nil {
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
	t.unanswered = len(direct) > 0 && !t.o.Answered()
	return t.tell(t.o.Kernel.Set(direct))
}

// tell holds mu.
func (t *TUN) tell(err error) error {
	if (err == nil) != (t.failed == nil) {
		if err != nil {
			t.o.Log.Warn("direct sites: the kernel doesn't take their addresses, retrying", "err", err)
		} else {
			t.o.Log.Info("direct sites: the kernel takes their addresses again")
		}
	}
	t.failed = err
	return err
}

// Problem is what keeps direct sites from working, as [dataplane.SitesProblem] has it.
func (t *TUN) Problem() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case t.failed != nil:
		return "refused"
	case t.unanswered:
		return "unanswered"
	}
	return ""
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
	return errors.Join(t.o.Kernel.Close(), t.Device.Close())
}
