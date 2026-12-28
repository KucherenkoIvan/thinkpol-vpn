//go:build linux && !android

package agent

import (
	"reflect"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// gateRuns: this OS can keep what strangers send away from a member's machine.
const gateRuns = true

func (n *Node) deviceInbound(reg *transport.Registry, users *host.Users) engine.Inbound {
	return withIngress{programInbound{&gateInbound{n: n, reg: reg, users: users}, reg}}
}

// gateInbound has a device's listeners on a gate's sockets, and a gate only while there
// are listeners. The data plane's goroutine alone calls it.
type gateInbound struct {
	n     *Node
	reg   *transport.Registry
	users *host.Users

	// All are zero without a gate.
	gate    *supervisor.DeviceGate
	own     *worker.OwnGate
	set     []supervisor.Listener
	links   map[string][]transport.PeerLink
	current []worker.SharedListener
}

func (g *gateInbound) Changed() <-chan struct{} { return nil }

func (g *gateInbound) Listeners(s netmap.Section) []engine.Listener {
	ls := g.wanted(s)
	if g.gate == nil && (len(ls) == 0 || !g.open()) {
		return nil
	}
	inbound, _ := dataplane.AcceptedInbound(s, g.reg, transport.SpaceID(g.n.state.Trust.SpaceID))
	if !reflect.DeepEqual(ls, g.set) || !reflect.DeepEqual(inbound.Links, g.links) {
		g.logInterfaces(ls)
		g.current = g.own.Update(g.gate.Set(ls, inbound.Links))
		g.set, g.links = ls, inbound.Links
	}
	return sharedListeners(g.reg, g.current)
}

func (g *gateInbound) open() bool {
	own, log := worker.NewOwnGate(), g.n.logs.Logger
	gate, err := supervisor.NewDeviceGate(supervisor.GateOptions{
		Space: transport.SpaceID(g.n.state.Trust.SpaceID), Transports: g.reg, TransportOptions: g.n.cfg.TransportOptions, Log: log,
		Hold: func(r *firewall.Reach) error { return g.users.Hold(supervisor.GateUID, r, log) },
	}, own.Connect)
	if err != nil {
		log.Error("no gate for the listeners", "err", err)
		return false
	}
	g.gate, g.own = gate, own
	return true
}

// wanted has each listener on the physical network's interface where the TUN takes the
// overlay alone: another VPN may have the machine's traffic then.
func (g *gateInbound) wanted(s netmap.Section) []supervisor.Listener {
	var out []supervisor.Listener
	for _, l := range s.Node.Listeners {
		if g.reg.SelfRouted(l.Transport) {
			continue
		}
		on := supervisor.Listener{Transport: l.Transport, Address: netmap.AddrPortString(l.Address), Settings: l.Settings}
		if !g.n.routesAll() {
			family := netcfg.IPv4
			if l.Address.Addr().Unmap().Is6() {
				family = netcfg.IPv6
			}
			r, _, err := netcfg.PhysicalDefault(family)
			if err != nil {
				continue // no network that others could come by
			}
			on.Interface = r.Interface
		}
		out = append(out, on)
	}
	return out
}

func (g *gateInbound) logInterfaces(ls []supervisor.Listener) {
	for _, l := range ls {
		if l.Interface != "" {
			g.n.logs.Info("others can come in by this interface alone, the default route's", "interface", l.Interface, "transport", l.Transport, "address", l.Address)
		}
	}
}

func (g *gateInbound) Stop() {
	if g.gate == nil {
		return
	}
	g.gate.Close()
	g.own.Close()
	*g = gateInbound{n: g.n, reg: g.reg, users: g.users}
}
