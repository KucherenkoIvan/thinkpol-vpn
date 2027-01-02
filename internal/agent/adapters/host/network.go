package host

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
)

type NetworkOptions struct {
	Namespace Namespace
	// Device is nil in a server's worker, which leaves the OS's routing and resolvers alone.
	// With one the transports' sockets must go around the TUN (LinkControl).
	Device *Device
	Users  *Users // nil: no transport is a program
	// EgressInterface: the server has one, and the worker's queries to its upstreams are
	// marked, for the supervisor's container table to tell them from the interface's own
	// packets.
	EgressInterface bool
	RetryAfter      time.Duration // of what the OS refuses of its resolvers or firewall
	// DNSPort 0 is 53; DNSListen, if valid, is the one address the resolver listens on and
	// takes queries from. Tests set them.
	DNSPort   uint16
	DNSListen netip.Addr
	// Followed, if set, is called, by any goroutine, once what passes the kill switch may be
	// another: a route table was enforced or closed, or ways were learned.
	Followed func()
	Log      *slog.Logger
}

// Network is what a data plane runs on: the TUN and its addresses, the OS routing table,
// and the node's resolver with the OS's pointed at it. A data plane starts with Begin, and
// what it opens then it closes, but for the resolver (CloseResolver). One goroutine uses
// it.
type Network struct {
	o NetworkOptions
	// mode is as of the last Begin.
	mode domain.Mode
	mu   sync.Mutex // Learn, and a machine in no space's kill switch, come from any goroutine
	// tun is the last TUN's name; sites, routes and learned are as of its start.
	tun     string
	sites   *sites.TUN // nil where rules by name decide no connection
	routes  *routeTable
	learned []firewall.LearnedWay

	resolver  *dns.Server // nil while closed
	upstreams []netip.AddrPort
	// asksOSResolvers: the resolver's upstreams are the OS's own resolvers.
	asksOSResolvers bool
	// upstreamsUnknown is set while the OS's own resolvers couldn't be read
	// yet: the OS configuration tells them at its first good read, from its
	// own goroutine.
	upstreamsUnknown atomic.Bool
	// systemCfg is the OS's resolver configuration while it should point at
	// the resolver; guard has why it doesn't.
	guard     *dnsGuard
	systemCfg dns.SystemConfig
	// letIn is what the machine's own firewall was last told; nil: nothing, or it failed.
	letIn   *firewall.MayEnter
	retryAt time.Time
}

func NewNetwork(o NetworkOptions) *Network {
	if o.Followed == nil {
		o.Followed = func() {}
	}
	return &Network{o: o, guard: &dnsGuard{}}
}

func (n *Network) inWorker() bool { return n.o.Device == nil }

func (n *Network) stack() *Stack {
	if n.inWorker() {
		return nil
	}
	return n.o.Device.Stack
}

func (n *Network) Begin(m domain.Mode) {
	n.mode = m
	n.guard.setMode(m)
}

// OpenInterface returns nil where there is none (tests).
func (n *Network) OpenInterface() (dataplane.InterfaceConfigurator, error) {
	c, err := n.o.Namespace.NewConfigurator(netcfg.OwnerOverlay)
	if err != nil || c == nil {
		return nil, err
	}
	return overlayInterface{c: c, n: n}, nil
}

func (n *Network) OpenTUN(name string, mtu int) (wgtun.Device, error) {
	dev, err := n.o.Namespace.NewTUN(name, mtu)
	if err != nil {
		return nil, err
	}
	n.tun = name
	// On macOS the kernel may pick the name ("utun" is the next free utunN).
	if own, err := dev.Name(); err == nil && own != "" {
		n.tun = own
	}
	n.sites = nil
	if n.inWorker() || n.o.Device.OpenSites == nil || n.mode == domain.ModeLAN {
		return dev, nil
	}
	if n.sites, err = n.o.Device.OpenSites(dev, n.tun, n.o.Device.ReapplyEvery(), n.o.Log); err != nil {
		return nil, errors.Join(err, dev.Close())
	}
	return n.sites, nil
}

// OpenRoutes returns nil in a worker.
func (n *Network) OpenRoutes() (dataplane.RouteTable, error) {
	if n.inWorker() {
		return nil, nil
	}
	// None for the node addresses alone, whose device's IPv6 goes around the tunnel.
	guard, stale := n.o.Device.NewGuard(), routetable.Guard(nil)
	if n.mode == domain.ModeLAN {
		guard, stale = nil, guard
	}
	rt, err := n.o.Device.NewRouteTable(n.o.Log, guard)
	if err != nil {
		return nil, err
	}
	// A start that connects takes a crashed run's routing over without clearing it, so its
	// guard goes here, under the route table's owner lock.
	if stale != nil {
		if err := stale.Close(); err != nil && !errors.Is(err, routetable.ErrGuardUnsupported) {
			n.o.Log.Warn("removing a previous run's IPv6 leak guard failed", "err", err)
		}
		if err := n.o.Device.clearSites(); err != nil {
			n.o.Log.Warn("removing what a previous run's direct sites needed failed", "err", err)
		}
	}
	n.mu.Lock()
	n.routes = newRouteTable(rt, n.mode, n.sites, n.o.Followed)
	n.mu.Unlock()
	n.o.Users.follow(n.routes, n.tun, n.o.Log)
	return n.routes, nil
}

// OpenRepeater returns nil where the node carries no broadcasts.
func (n *Network) OpenRepeater() dataplane.Repeater {
	if n.inWorker() || n.o.Device.NewRepeater == nil {
		return nil
	}
	return n.o.Device.NewRepeater(n.o.Log)
}

// Clear removes what a crashed run left of its TUN's and route table's routes: they
// outlive its data plane, and would block traffic.
func (n *Network) Clear() {
	if !n.inWorker() {
		n.o.Device.clearNetwork(n.o.Log)
	}
}

// Routed is whether the OS sends traffic into the TUN.
func (n *Network) Routed() bool {
	_, ok := n.exempt()
	return ok
}

func (n *Network) exempt() (routetable.Exempt, bool) {
	if n.routes == nil {
		return routetable.Exempt{}, false
	}
	return n.routes.exempt()
}

// Changed is nil without a route table.
func (n *Network) Changed() <-chan struct{} {
	if n.routes == nil {
		return nil
	}
	return n.routes.rt.Changed()
}

// Learn has ways reached by the physical network, by a route each where links need one,
// and past the kill switch from its next Hold on.
func (n *Network) Learn(ctx context.Context, ways []learned.Way) {
	defer n.o.Followed()
	var pass []firewall.LearnedWay
	var addrs []netip.Addr
	for _, w := range ways {
		pass = append(pass, firewall.LearnedWay(w))
		addrs = append(addrs, w.To.Addr())
	}
	n.mu.Lock()
	n.learned = pass
	routes := n.routes
	n.mu.Unlock()
	if routes == nil || !n.o.Device.LinksNeedRoutes {
		return
	}
	if err := routes.SetLearned(ctx, addrs); err != nil {
		n.o.Log.Warn("routes to a p2p link failed", "err", redact.Error(err))
	}
}

// RouteTo gives the link to a server its route beside another VPN (routetable's doc.go,
// "The links' sockets"), where it needs one, for a machine that has no data plane. Until
// forget, Learn adds others.
func (n *Network) RouteTo(ctx context.Context, server netip.Addr) (forget func(), err error) {
	if !n.o.Device.LinksNeedRoutes {
		n.o.Followed()
		return func() {}, nil
	}
	rt, err := n.o.Device.NewRouteTable(n.o.Log, nil)
	if err != nil {
		return nil, err
	}
	routes := newRouteTable(rt, domain.ModeLAN, nil, n.o.Followed)
	// Nothing of an earlier tunnel or link passes the kill switch.
	set := func(to *routeTable) { n.mu.Lock(); n.tun, n.learned, n.routes = "", nil, to; n.mu.Unlock() }
	set(routes)
	forget = func() { _ = routes.Close(); set(nil) }
	want := dataplane.RouteTableWant{TUN: tun.DefaultName}
	if server.IsValid() {
		want.Bypass = []netip.Addr{server}
	}
	if err := routes.Enforce(ctx, want); err != nil {
		forget()
		return nil, err
	}
	return forget, nil
}

// RetryAt is when to RetrySystem; zero is never.
func (n *Network) RetryAt() time.Time { return n.retryAt }

// DNSCounters is nil without a resolver.
func (n *Network) DNSCounters() any {
	if n.resolver == nil {
		return nil
	}
	return n.resolver.Counters()
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
