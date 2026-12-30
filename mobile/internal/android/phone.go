// Package android is the host of a node in an Android app, in place of what package host
// binds elsewhere: the VPN is Android's, made by the app's holder process, and the node's
// process is outside of it, with a TCP/IP stack of its own for what it asks the overlay.
//
// Android makes a VPN whole: its addresses, routes, resolver and MTU change only with a new
// one, whose TUN replaces the last, and while it does some new connections of other apps go
// around both. So a VPN is made anew only when it has to be ([routes]).
package android

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// MTU is the least that every link carries, and IPv6's minimum.
const MTU = 1280

// Resolver is where Android asks for names. It can't be the phone's own address, which its
// packets never leave for, and this one is in no space and no network: IPv4's dummy address
// (RFC 7600).
var Resolver = netip.AddrFrom4([4]byte{192, 0, 0, 8})

// Holder is the app's process that Android knows as the VPN.
type Holder interface {
	// SetUp makes the VPN, in place of the last, and returns its TUN, which is the caller's.
	// One that is up as v says stays: a node that starts again finds it. A nil TUN is none:
	// a machine that joins reaches the overlay without the phone's packets.
	SetUp(v VPN) (wgtun.Device, error)
	// TakeDown leaves the phone without a VPN.
	TakeDown() error
	// Covers is whether the VPN is for the app that has this socket of the phone; from is
	// the phone's end. It isn't where nobody has it.
	Covers(protocol byte, from, to netip.AddrPort) bool
	// SitesChanged says that sites go another way from now on. Apps should ask for their
	// names again, and open new connections.
	SitesChanged()
}

type VPN struct {
	Addresses []netip.Prefix `json:"addresses"`
	Routes    []netip.Prefix `json:"routes"`
	// Excluded are parts of Routes that stay outside.
	Excluded []netip.Prefix `json:"excluded"`
	Resolver netip.Addr     `json:"resolver"`
	Search   []string       `json:"search"`
	MTU      int            `json:"mtu"`
	// Apps are the only ones that it is for; empty is every app.
	Apps []string `json:"apps"`
}

// Network is the phone's, which isn't the VPN; zero is none.
type Network struct {
	Address   netip.Prefix // the phone's IPv4 one
	Gateway   netip.Addr
	Resolvers []netip.Addr
}

// errNoNetwork is also what the node hears until the holder has told the first.
var errNoNetwork = errors.New("the phone has no network")

var errNoAddress = errors.New("the node has no address to ask from")

type Phone struct {
	holder Holder
	stack  *ipstack.Stack
	sites  *dns.Sites

	mu      sync.Mutex
	network Network
	// resolversChanged is the node's while it resolves names for the phone.
	resolversChanged func([]netip.Addr)
	addresses        []netip.Prefix // the node's own
	search           []string
	tun              *tun // of the last start
}

func New(h Holder) (*Phone, error) {
	p := &Phone{holder: h, sites: &dns.Sites{}}
	var err error
	p.stack, err = ipstack.New(MTU, p.send)
	return p, err
}

func (p *Phone) SetNetwork(n Network) {
	p.mu.Lock()
	p.network = n
	changed := p.resolversChanged
	p.mu.Unlock()
	if changed != nil {
		changed(n.Resolvers)
	}
}

// Moved ends what goes direct by the network before.
func (p *Phone) Moved() {
	if d := p.vpnNow(); d != nil {
		d.direct.EndAll()
	}
}

func (p *Phone) now() Network {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.network
}

// send takes a packet of the stack's to the phone, if it is the resolver's, or else to the
// overlay.
func (p *Phone) send(packet []byte) {
	p.mu.Lock()
	t := p.tun
	p.mu.Unlock()
	if t != nil {
		t.send(packet)
	}
}

func (p *Phone) Namespace() host.Namespace {
	return host.Namespace{
		NewConfigurator: func(netcfg.Owner) (netcfg.Configurator, error) { return configurator{p: p}, nil },
		NewTUN: func(string, int) (wgtun.Device, error) {
			t := newTUN(p.stack.Take, p.own)
			p.mu.Lock()
			defer p.mu.Unlock()
			p.tun = t
			return t, nil
		},
	}
}

// Device is one run's: the next one may be in another space, where the addresses of this one's
// sites mean nothing.
func (p *Phone) Device() host.Device {
	p.sites.Forget()
	return host.Device{
		NewGuard: func() routetable.Guard { return nil },
		NewRouteTable: func(log *slog.Logger, _ routetable.Guard) (host.RouteTable, error) {
			return &routes{p: p, log: log}, nil
		},
		ClearConfig:     func(netcfg.Owner) error { return nil },
		ClearRouteTable: func(routetable.Guard) error { return p.holder.TakeDown() },
		SetSystemDNS: func(c dns.SystemConfig) (dns.System, error) {
			s := system{p}
			return s, s.Update(c)
		},
		RestoreDNS: func() error { return nil },
		SystemUpstreams: func([]netip.Addr) ([]netip.Addr, error) {
			n := p.now()
			if len(n.Resolvers) == 0 {
				return nil, errNoNetwork
			}
			return n.Resolvers, nil
		},
		Subnets:       func() []netip.Prefix { return nil },
		NewKillSwitch: func() host.Firewall { return nil }, // Android has one of its own
		PassUsers:     func([]uint32, *firewall.Confined) error { return nil },
		Stack: &host.Stack{
			Net:          dns.Net{ListenPacket: p.stack.ListenPacket, Listen: p.stack.Listen, Dial: p.dial},
			Sites:        p.sites,
			Resolver:     Resolver,
			SitesChanged: p.holder.SitesChanged,
			Search: func(zones []string) {
				p.mu.Lock()
				defer p.mu.Unlock()
				p.search = zones
			},
		},
	}
}

func (p *Phone) BlobNet() blobs.Net {
	return blobs.Net{Listen: p.stack.Listen, Dial: func(ctx context.Context, local netip.Addr, remote netip.AddrPort) (net.Conn, error) {
		return p.stack.Dial(ctx, "tcp", local, remote)
	}}
}

func (p *Phone) Ways() engine.DeviceWays {
	return engine.DeviceWays{
		Physical: func() (local, gateway netip.Addr) { n := p.now(); return n.Address.Addr(), n.Gateway },
		Attached: func() ([]netip.Prefix, error) {
			if n := p.now(); n.Address.IsValid() {
				return []netip.Prefix{n.Address}, nil
			}
			return nil, errNoNetwork
		},
	}
}

func (p *Phone) dial(ctx context.Context, network, address string) (net.Conn, error) {
	to, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	own := p.addresses
	p.mu.Unlock()
	for _, a := range own {
		if a.Addr().Is4() == to.Addr().Is4() {
			return p.stack.Dial(ctx, network, a.Addr(), to)
		}
	}
	return nil, errNoAddress
}

// own is whether a is the node's.
func (p *Phone) own(a netip.Addr) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, o := range p.addresses {
		if o.Addr() == a {
			return true
		}
	}
	return false
}

// configurator keeps the addresses for the VPN made next.
type configurator struct {
	netcfg.Configurator // nil: a node's interface is only applied and closed
	p                   *Phone
}

func (c configurator) Apply(_ context.Context, cfg netcfg.Config) error {
	c.p.mu.Lock()
	defer c.p.mu.Unlock()
	c.p.addresses = nil
	for _, i := range cfg.Interfaces {
		for _, a := range i.Addrs {
			c.p.addresses = append(c.p.addresses, netip.PrefixFrom(a.Addr(), a.Addr().BitLen()))
		}
	}
	return nil
}

func (configurator) Close() error { return nil }

// system is Android's resolver configuration, which is the VPN's.
type system struct{ p *Phone }

func (s system) Update(c dns.SystemConfig) error {
	s.p.mu.Lock()
	s.p.resolversChanged = c.Upstreams
	resolvers := s.p.network.Resolvers
	s.p.mu.Unlock()
	// What the node has read may be from before the last change: none is told while it stands still.
	if c.Upstreams != nil && len(resolvers) > 0 {
		c.Upstreams(resolvers)
	}
	return nil
}

func (system) Problem() error { return nil }

func (s system) Restore() error { return s.Update(dns.SystemConfig{}) }
