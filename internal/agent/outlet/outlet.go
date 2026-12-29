//go:build !windows

package outlet

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/netutil"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ifbind"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
)

const (
	// With as many TCP connections as there may be, both directions of each and all that they
	// grow by hold less than 256 MB.
	tcpBuffer = 32 << 10
	tcpSpare  = 80 << 20

	keepAlive = time.Hour
)

// Network is the machine's, as the outlet sees it.
type Network struct {
	// Uplink is the interface that the members' traffic leaves by, empty where there is none.
	Uplink     string
	IPv4, IPv6 bool
	// Leaves are Uplink's own IPv4 addresses.
	Leaves []netip.Addr
	// Own are all of the machine's addresses, and On the networks that it is on.
	Own []netip.Addr
	On  []netip.Prefix
}

// outlet opens what members send by the sockets of this process.
type outlet struct {
	*ipstack.Forwarder
	resolver *dns.Server
	now      atomic.Pointer[state]
}

type state struct {
	supervisor.OutletConfig
	Network
	members map[netip.Addr]netip.Addr // each address's first
}

func newOutlet(out func(packet []byte), log *slog.Logger) (*outlet, error) {
	o := &outlet{}
	o.now.Store(&state{})
	control := ifbind.Control(func(netip.Addr) (ifbind.Interface, error) {
		if up := o.now.Load().Uplink; up != "" {
			return ifbind.Interface{Name: up}, nil
		}
		return ifbind.Interface{}, errors.New("no uplink")
	})
	fits := func(p []byte) { // a datagram that doesn't is dropped, as on any way that is too narrow
		if len(p) <= o.now.Load().MTU {
			out(p)
		}
	}
	var err error
	o.Forwarder, err = ipstack.NewForwarder(ipstack.Options{
		MTU: 1280, Out: fits, Control: control, Buffer: tcpBuffer, Spare: ipstack.Bound{All: tcpSpare, One: tcpSpare / 4}, KeepAlive: keepAlive,
		Goes: func(t ipstack.Target) bool { return o.now.Load().goes(t.At) },
		Owner: func(a netip.Addr) (netip.Addr, bool) {
			m, ok := o.now.Load().members[a]
			return m, ok
		},
		Connections: ipstack.Bound{All: 2048, One: 512},
		Sockets:     ipstack.Bound{All: 1024, One: 256},
	})
	if err != nil {
		return nil, err
	}
	o.resolver = dns.New(dns.Options{Log: log, Control: control, Net: dns.Net{
		ListenPacket: o.Stack.ListenPacket,
		Listen: func(at netip.AddrPort) (net.Listener, error) {
			l, err := o.Stack.Listen(at)
			if err != nil {
				return nil, err
			}
			return netutil.LimitListener(l, 64), nil // they count towards no bound of the forwarder's
		},
		Dial: func(context.Context, string, string) (net.Conn, error) { return nil, syscall.EHOSTUNREACH }, // it asks no other exit
	}})
	return o, nil
}

// goes is whether members reach a: what this refuses, nothing else does.
func (s *state) goes(a netip.Addr) bool {
	in := func(ps []netip.Prefix) bool {
		return slices.ContainsFunc(ps, func(p netip.Prefix) bool { return p.Contains(a) })
	}
	switch {
	case a.Is4() && !s.IPv4, a.Is6() && !s.IPv6:
		return false
	case in(s.Networks), slices.Contains(s.Own, a):
		return false
	}
	return in(s.Allowed) || !in(s.On) && !supervisor.EgressRefused(a, nil)
}

// set ends what the outlet's new orders, or the machine's new network, don't let on.
func (o *outlet) set(c supervisor.OutletConfig, n Network) {
	s := &state{OutletConfig: c, Network: n, members: map[netip.Addr]netip.Addr{}}
	for _, p := range c.Peers {
		for _, a := range p {
			s.members[a] = p[0]
		}
	}
	was := o.now.Swap(s)
	if reflect.DeepEqual(was, s) { // else each router's word on the network empties the resolver's cache
		return
	}
	moved := was.Uplink != n.Uplink || slices.ContainsFunc(was.Leaves, func(a netip.Addr) bool { return !slices.Contains(n.Leaves, a) })
	if moved {
		o.EndAll()
	} else {
		o.Recheck()
	}
	o.Stack.SetMTU(c.MTU)
	ups := slices.DeleteFunc(slices.Clone(c.Upstreams), func(u netip.AddrPort) bool { return !s.goes(u.Addr()) })
	o.resolver.SetUpstreams(ups)
	names := dns.Config{Clients: c.Networks, Overlay: c.Networks}
	if len(c.Upstreams) > 0 {
		names.Listen = c.Addresses
	}
	o.resolver.Update(names)
}

// take is for a packet of a member's.
func (o *outlet) take(p []byte) {
	_, to, ok := packet.Addresses(p)
	switch {
	case !ok:
	case slices.Contains(o.now.Load().Addresses, to): // the resolver's, or refused by the stack
		o.Stack.Take(p)
	case !o.Take(p):
		o.Refuse(p) // of TCP: it takes no notice of the next then
		if u := ipstack.Unreachable(p); u != nil {
			o.Out(u)
		}
	}
}
