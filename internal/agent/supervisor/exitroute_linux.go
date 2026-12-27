//go:build linux && !android

package supervisor

import (
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"slices"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/egress"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
)

// With Options.EgressInterface the root namespace holds two ways out, and policy
// routing sends each packet to its own:
//
//	5310  the members' packets, where the mode can tell them from the dials, and to
//	      the address, protocol and port of a dial by the interface
//	5311  to another dial's address, protocol and port (as destination port, and as source
//	      port for the reverse-path lookup of the answers): the main table;
//	      a learned address's only with the worker's own port at this end
//	5312  what else keeps the main table's routes, its default one aside
//	5313  the members' packets, and what is from the interface's own addresses
//
// exitTable has a default route by the interface per family it carries, and always an
// unreachable one of a worse metric in each: the kernel takes the interface's routes
// away with it, and what is left refuses. The isolation tables let the members' packets
// out by that interface alone, so a route lost or late refuses them too. netcfg's owner
// removes the rules and routes on Close, at a successor's start and in ClearLeftovers.
const (
	exitTable        = 0x7471
	exitRulePriority = 5310
)

// membersRouting are an isolation's own rules, by when they are asked: before the
// dials', and after them, first those of the main table. local are destinations of
// exitTable's that stay with the main table.
type membersRouting struct {
	before, main, after []netcfg.Rule
	local               []netip.Prefix
}

func exitRouting(m membersRouting, exit egress.Interface, dials []Dial, ipv6 bool) netcfg.Config {
	var c netcfg.Config
	add := func(priority int, rules ...netcfg.Rule) {
		for _, r := range rules {
			r.Priority = exitRulePriority + priority
			if (ipv6 || r.Family == netcfg.IPv4) && !slices.Contains(c.Rules, r) {
				c.Rules = append(c.Rules, r)
			}
		}
	}
	add(0, m.before...)
	for _, d := range dials {
		a := d.Address.Addr().Unmap()
		r := netcfg.Rule{Family: netcfg.FamilyOf(a), Dst: netip.PrefixFrom(a, a.BitLen()), Proto: unix.IPPROTO_UDP}
		if d.Network == "tcp" {
			r.Proto = unix.IPPROTO_TCP
		}
		out, back := r, r
		out.DstPort, back.SrcPort = d.Address.Port(), d.Address.Port()
		out.SrcPort, back.DstPort = d.From, d.From
		if d.ByEgressInterface {
			out.Table = exitTable
			add(0, out) // the way back is the interface's addresses', or the transit's
			continue
		}
		add(1, out, back)
	}
	add(2, m.main...)
	add(3, m.after...)
	for _, a := range exit.Addrs {
		add(3, netcfg.Rule{Family: netcfg.FamilyOf(a), Src: netip.PrefixFrom(a, a.BitLen()), Table: exitTable})
	}

	route := func(r netcfg.Route) {
		if r.Table = exitTable; ipv6 || r.Dst.Addr().Is4() {
			c.Routes = append(c.Routes, r)
		}
	}
	for i, all := range []netip.Prefix{netip.PrefixFrom(netip.IPv4Unspecified(), 0), netip.PrefixFrom(netip.IPv6Unspecified(), 0)} {
		if [2]bool{exit.IPv4, exit.IPv6}[i] {
			route(netcfg.Route{Dst: all, Interface: exit.Name})
		}
		route(netcfg.Route{Dst: all, Type: netcfg.RouteUnreachable, Metric: 2048})
	}
	for _, p := range m.local {
		route(netcfg.Route{Dst: p, Type: netcfg.RouteThrow})
	}
	return c
}

// routeExit makes the root namespace's routing exitRouting's. A failure leaves the
// members refused, not leaking, so it is reported (Egress) and tried again on the next
// change. The caller holds setMu.
func (s *Supervisor) routeExit() {
	if s.opts.EgressInterface == "" {
		return
	}
	s.mu.Lock()
	var dials []Dial
	for _, w := range s.workers {
		_, d := w.egressRules()
		dials = append(append(dials, d...), w.learned()...)
	}
	exit, was := s.exit, s.routeErr
	s.mu.Unlock()
	_, err := s.opts.sysctls.Read(forwardingKeys[1])
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = s.root.Apply(ctx, exitRouting(s.iso.membersRouting(), exit, dials, !errors.Is(err, fs.ErrNotExist)))
	if err != nil && (was == nil || was.Error() != err.Error()) {
		s.log.Error("routing the members' traffic to the egress interface: they have no internet", "interface", s.opts.EgressInterface, "err", err)
	}
	s.mu.Lock()
	s.routeErr = err
	s.mu.Unlock()
}
