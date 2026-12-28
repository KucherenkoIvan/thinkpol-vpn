package dataplane

import (
	"crypto/sha256"
	"fmt"
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// RuleStatus quotes nothing from the rules but the exit picked: skipped rules are
// named by origin and position.
type RuleStatus struct {
	// SplitTunnel is the device's own choice, even when the map can't build it
	// (SplitTunnelUnavailable).
	SplitTunnel            rules.SplitTunnel
	SplitTunnelUnavailable bool
	// Exit is rules.Local.Exit, also while the map doesn't offer it.
	Exit string
	// Direct4 and Direct6 count the prefixes that go around the tunnel.
	Direct4, Direct6 int
	// Skipped are the rules not enforced as written.
	Skipped []rules.Skip
	// DefaultExitNodes are, per family (IPv4, IPv6), the exit node that carries the
	// internet no other route names. That isn't always the default rule's chain:
	// rules before it may take every address. Zero for a family whose background
	// isn't a chain's.
	DefaultExitNodes [2]netmap.NodeID
}

// One device per exit, since each claims the internet as allowed IPs.
func exitDevice(exit netmap.NodeID) string { return "exit-" + exit.String() }

func chainExits(chains []netmap.Chain, peers []OverlayPeer) map[string]netmap.NodeID {
	usable := make(map[netmap.NodeID]bool, len(peers))
	for _, p := range peers {
		usable[p.ID] = true
	}
	out := make(map[string]netmap.NodeID, len(chains))
	for _, c := range chains {
		if usable[c.ExitNode] {
			out[c.Name] = c.ExitNode
		}
	}
	return out
}

func (e *Engine) layout(oc OverlayConfig) map[string][]devicePeer {
	want := overlayOnly(oc)
	exits := e.usedExits
	if len(exits) == 0 {
		return want
	}
	var overlay []devicePeer
	for _, p := range want[OverlayDevice] {
		if !exits[p.ID] {
			overlay = append(overlay, p)
			continue
		}
		p.AllowedIPs = exitAllowedIPs(p.Addresses, oc)
		want[exitDevice(p.ID)] = []devicePeer{p}
	}
	want[OverlayDevice] = overlay
	return want
}

// exitAllowedIPs hold, of the overlay, only the exit node's own addresses, so an
// exit can't pass its packets off as another peer's.
func exitAllowedIPs(own []netip.Addr, oc OverlayConfig) []netip.Prefix {
	var b lists.Builder
	b.AddSet(lists.All().Minus(prefixSet(oc.Networks)))
	for _, a := range own {
		_ = b.AddPrefix(netip.PrefixFrom(a, a.BitLen()))
	}
	s, _ := b.Build()
	out := s.Prefixes()
	if oc.IPv6Off != nil {
		out = slices.DeleteFunc(out, func(p netip.Prefix) bool { return p.Addr().Is6() })
	}
	return out
}

func prefixSet(prefixes []netip.Prefix) *lists.Set {
	var b lists.Builder
	for _, p := range prefixes {
		_ = b.AddPrefix(p)
	}
	s, _ := b.Build()
	return s
}

type ruleInput struct {
	rules   []netmap.Rule
	presets netmap.RulePresets
	blobs   []netmap.BlobRef
}

func ruleInputOf(s netmap.Section) *ruleInput {
	return &ruleInput{rules: s.Rules, presets: s.Presets, blobs: s.Blobs}
}

// compileRules's result routes nothing until the next layout and router table.
// A preset the map can't build, or whose chain can't carry traffic, fails
// closed and is reported as ErrSplitTunnelUnavailable.
func (e *Engine) compileRules(s *ruleInput, networks []netip.Prefix) error {
	space, presets := rules.WithExit(s.rules, s.presets, e.ownRules.Exit)
	entries, err := rules.Effective(space, presets, e.ownRules)
	if _, ok := e.chainExit[presets.Chain]; err == nil && e.ownRules.SplitTunnel != rules.SplitTunnelSpace && !ok {
		err = fmt.Errorf("%w: chain unavailable", rules.ErrSplitTunnelUnavailable)
	}
	standIns := make(map[[32]byte]bool)
	t := rules.Compile(entries, rules.Options{
		Overlay: networks,
		GeoIP:   e.geoip(s.blobs, standIns),
		Chain:   func(name string) bool { _, ok := e.chainExit[name]; return ok },
	})
	inUse := standIns
	for _, b := range s.blobs {
		inUse[b.SHA256] = true
	}
	for sum := range e.geoipSets {
		if !inUse[sum] {
			delete(e.geoipSets, sum)
		}
	}
	e.ruleTable = t
	e.nameRules = rules.CompileNames(entries, rules.Options{Chain: func(name string) bool { _, ok := e.chainExit[name]; return ok }})
	e.ruleInput = s
	e.ruleNetworks = networks
	e.usedExits = make(map[netmap.NodeID]bool)
	for _, c := range t.Chains() {
		e.usedExits[e.chainExit[c]] = true
	}
	e.ruleStatus = RuleStatus{SplitTunnel: e.ownRules.SplitTunnel, SplitTunnelUnavailable: err != nil, Exit: e.ownRules.Exit, Skipped: slices.Clone(t.Skipped())}
	for f, a := range t.Background() {
		if a.Kind == netmap.ActionChain {
			e.ruleStatus.DefaultExitNodes[f] = e.chainExit[a.Chain]
		}
	}
	for _, p := range t.Direct().Prefixes() {
		if p.Addr().Is4() {
			e.ruleStatus.Direct4++
		} else {
			e.ruleStatus.Direct6++
		}
	}
	return err
}

// geoip falls back to the previous version cfg.StandIn has, noted in standIns
// so its decoded set is kept. A name two blobs claim resolves to nothing.
func (e *Engine) geoip(blobs []netmap.BlobRef, standIns map[[32]byte]bool) func(string) (*lists.Set, bool) {
	named := make(map[string][]netmap.BlobRef)
	for _, b := range blobs {
		if b.Kind == netmap.BlobGeoIP && b.Name != "" {
			named[b.Name] = append(named[b.Name], b)
		}
	}
	return func(name string) (*lists.Set, bool) {
		refs := named[name]
		if len(refs) != 1 {
			return nil, false
		}
		ref := refs[0]
		if s, ok := e.geoipSets[ref.SHA256]; ok {
			return s, true
		}
		var b []byte
		ok := false
		if e.cfg.Blobs != nil {
			b, ok = e.cfg.Blobs(ref)
		}
		if !ok && e.cfg.StandIn != nil {
			var prev netmap.BlobRef
			if prev, b, ok = e.cfg.StandIn(ref.Kind, ref.Name); ok && prev.Kind == ref.Kind && prev.Name == ref.Name {
				ref = prev
				standIns[ref.SHA256] = true
				if s, cached := e.geoipSets[ref.SHA256]; cached {
					return s, true
				}
			} else {
				ok = false
			}
		}
		if !ok {
			return nil, false
		}
		if uint64(len(b)) != ref.Size || sha256.Sum256(b) != ref.SHA256 {
			e.debug("geoip blob does not match its reference", "list", name)
			return nil, false
		}
		s, err := lists.Decode(b)
		if err != nil {
			e.debug("geoip blob does not decode", "list", name, "err", err)
			return nil, false
		}
		e.geoipSets[ref.SHA256] = s
		return s, true
	}
}

// In route-table mode direct destinations never enter the TUN; one that does
// anyway is dropped and counted rather than sent through an exit, but with
// EngineConfig.CarryDirect. A chain's without an egress is blocked.
func (e *Engine) ruleRoutes(egresses map[string]*router.Egress) []router.Route {
	if e.ruleTable == nil {
		return nil
	}
	routes := e.ruleTable.Routes()
	carrier := e.directCarrier()
	out := make([]router.Route, 0, len(routes))
	for _, r := range routes {
		if r.Action.Kind == netmap.ActionDirect {
			r.Action = carrier
		}
		rt := router.Route{Prefix: r.Prefix, Direct: r.Action.Kind == netmap.ActionDirect}
		if exit, ok := e.chainExit[r.Action.Chain]; ok && r.Action.Kind == netmap.ActionChain {
			rt.Egress = egresses[exitDevice(exit)]
		}
		out = append(out, rt)
	}
	return out
}

// directCarrier is what the router does with a direct destination.
func (e *Engine) directCarrier() netmap.Action {
	t := e.ruleTable
	switch {
	case !e.cfg.CarryDirect:
	case t.Default().Kind == netmap.ActionChain:
		return t.Default()
	case len(t.Chains()) > 0:
		return netmap.Action{Kind: netmap.ActionChain, Chain: t.Chains()[0]}
	}
	return netmap.Direct
}

// SetRules enforces l at once, without waiting for a map. A preset the map
// can't build fails closed and is reported with rules.ErrSplitTunnelUnavailable.
// When laying the result out fails, the engine keeps l all the same for the
// next Apply; Status's Rules say what the router enforces meanwhile.
func (e *Engine) SetRules(l rules.Local) error {
	e.serial.Lock()
	defer e.serial.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrEngineClosed
	}
	e.ownRules = l
	defer e.updateDNS()
	return e.recompileRules(e.routeTableWant)
}

// Call ReloadRules when a list the rules use arrives.
func (e *Engine) ReloadRules() error {
	e.serial.Lock()
	defer e.serial.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrEngineClosed
	}
	defer e.updateDNS()
	return e.recompileRules(func() RouteTableWant {
		w := e.routeTableWant()
		w.ListArrived = true
		return w
	})
}

func (e *Engine) recompileRules(routes func() RouteTableWant) error {
	if e.ruleInput == nil || e.overlay == nil {
		return nil // the first Apply that can run compiles them
	}
	unavailable := e.compileRules(e.ruleInput, e.ruleNetworks)
	_, err := e.routes.around(e.ctx, e.ruleTable.Direct(), func() (Step, error) {
		want := e.assign(*e.overlay)
		if err := e.devices.remove(want, true, e.paths, e.setTable); err != nil {
			return "", err
		}
		if err := e.devices.add(want, e.paths, e.mtu); err != nil {
			return "", err
		}
		return "", e.setTable()
	}, routes, nil)
	if err != nil {
		return err
	}
	return unavailable
}

func (e *Engine) setTable() error {
	if f := e.cfg.TableFault; f != nil {
		if err := f(); err != nil {
			return err
		}
	}
	t := e.table()
	if err := e.router.SetTable(t); err != nil {
		return err
	}
	e.routedRules, e.routedExit = e.ruleStatus, len(t.Forward) > 0
	return nil
}
