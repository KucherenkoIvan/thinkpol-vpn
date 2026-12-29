package sites

import (
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
)

// OwnMTU is of a TUN for direct sites alone. Their connections end in this process, so their
// packets needn't fit any network, and the work is by the packet.
const OwnMTU = 9000

// OwnAddress is that TUN's.
func OwnAddress() netip.Prefix {
	of := dns.DirectSites()
	return netip.PrefixFrom(of.Addr().Next(), of.Bits())
}

// Own is a computer's whose kernel can't take a direct site's packets around the tunnel (macOS,
// Windows): this process opens their connections, by Control.
type Own struct {
	// TUN is for the addresses in [dns.DirectSites] alone, and Name its name.
	TUN     wgtun.Device
	Name    string
	Control func(network, address string, c syscall.RawConn) error
	// Network is the one that Control binds to now, and empty where there is none.
	Network func() string
	// Passage is nil where all of this process's connections get out.
	Passage Passage

	mu   sync.Mutex
	used map[netip.Addr]time.Time // when there last was a connection
	// opening is held while Passage.Open runs, and opened has what it was told.
	opening sync.Mutex
	opened  []netip.Addr
	closed  bool
}

// Passage lets this process's connections to real addresses out.
type Passage interface {
	// Open is for these alone. A connection to another waits for it.
	Open(real []netip.Addr) error
	Close() error
}

// options are the stack's that has the connections: as many as a phone's.
func (o *Own) options(goes func(ipstack.Target) bool) ipstack.Options {
	return ipstack.Options{
		MTU: OwnMTU, Buffer: 128 << 10, Control: o.control,
		Connections: ipstack.Bound{All: 1024, One: 1024},
		Sockets:     ipstack.Bound{All: 512, One: 512},
		Goes: func(t ipstack.Target) bool {
			ok := goes(t)
			if ok && t.Name != "" && o.Passage != nil {
				o.mu.Lock()
				defer o.mu.Unlock()
				o.used[t.At] = time.Now()
			}
			return ok
		},
	}
}

func (o *Own) control(network, address string, c syscall.RawConn) error {
	to, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if err := o.open(to.Addr()); err != nil {
		return err
	}
	return o.Control(network, address, c)
}

// open is for one more, or with none for those still in use: none is closed while it may be.
func (o *Own) open(one netip.Addr) error {
	if o.Passage == nil {
		return nil
	}
	o.opening.Lock()
	defer o.opening.Unlock()
	if o.closed {
		return net.ErrClosed
	}
	if one.IsValid() && slices.Contains(o.opened, one) { // for another that waited
		return nil
	}
	o.mu.Lock()
	maps.DeleteFunc(o.used, func(_ netip.Addr, last time.Time) bool { return time.Since(last) > ipstack.UnusedFor })
	all := slices.SortedFunc(maps.Keys(o.used), netip.Addr.Compare)
	o.mu.Unlock()
	if len(all) == 0 && len(o.opened) == 0 {
		return nil
	}
	err := o.Passage.Open(all) // the same ones too: the network may be another
	if err == nil {
		o.opened = all
	}
	return err
}

func (o *Own) close() error {
	if o.Passage == nil {
		return o.TUN.Close()
	}
	o.opening.Lock()
	defer o.opening.Unlock()
	o.closed = true
	return errors.Join(o.Passage.Close(), o.TUN.Close())
}

// take has the sites' connections opened until the TUN closes. What is no connection, a ping,
// goes nowhere.
func (o *Own) take(d *Direct, log *slog.Logger) {
	go func() {
		for range o.TUN.Events() { // nobody else reads them
		}
	}()
	bufs, sizes := make([][]byte, o.TUN.BatchSize()), make([]int, o.TUN.BatchSize())
	for i := range bufs {
		bufs[i] = make([]byte, headroom+OwnMTU)
	}
	for {
		n, err := o.TUN.Read(bufs, sizes, headroom)
		for i := range n {
			p := bufs[i][headroom : headroom+sizes[i]]
			if _, _, ok := packet.FlowOf(p); ok && !d.Take(p) {
				d.Refuse(p)
			}
		}
		if err != nil {
			if !errors.Is(err, os.ErrClosed) {
				log.Error("direct sites: their TUN has failed, so none opens", "err", err)
			}
			return
		}
	}
}
