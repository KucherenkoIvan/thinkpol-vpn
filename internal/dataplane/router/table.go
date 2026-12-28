package router

import (
	"fmt"
	"net/netip"
	"slices"
)

// Route with a nil Egress blocks its destinations, unless it is Direct.
type Route struct {
	Prefix netip.Prefix
	Egress *Egress
	// Direct destinations go around the tunnel: OS routes keep them out of
	// the TUN, so one that enters it anyway is dropped (Counters.Direct),
	// never sent through an exit. A Direct route has no Egress.
	Direct bool
}

var direct = &Egress{name: "(direct)"}

// Table: within each list the longest matching prefix wins, so first-match
// rules must be compiled into disjoint prefixes before they get here.
type Table struct {
	// Overlay networks: a destination inside one is classified by Peers alone.
	Overlay []netip.Prefix
	Peers   []Route
	// Rules route every destination outside Overlay.
	Rules []Route
	// Local are the node's own overlay addresses. An egress drops what it
	// decrypts for anything else, so a peer can't use the node as a router
	// into its other networks.
	Local []netip.Addr
	// Forward egresses also write packets for destinations outside the
	// overlay to the TUN: the node is its space's exit.
	Forward []*Egress
	// ReflectLocal writes packets read from the TUN for a Local address
	// back into it. macOS routes its own address on a point-to-point utun
	// into the utun, so without this the node's processes never reach a
	// service on its overlay address (its resolver).
	ReflectLocal bool
	// LocalSourcesOnly is for a node that never forwards the OS's traffic, one
	// that isn't closed off. IPv6 link-local sources are dropped always; an IPv4 one is the
	// exit's root namespace, telling a member that its packet is too long
	// (supervisor.DefaultTransitIPv4).
	LocalSourcesOnly bool
	// Way, if set, decides the packet that was just read, ahead of the routes; false leaves
	// it to them. No egress blocks it.
	Way func() (*Egress, bool)
}

type compiled struct {
	overlay, peers, rules lpm
	local                 map[netip.Addr]bool
	forward               map[*Egress]bool
	reflect, localOnly    bool
	way                   func() (*Egress, bool)
}

// sendsFrom keeps back sources WireGuard's peers would drop anyway.
func (c *compiled) sendsFrom(src netip.Addr) bool {
	if c.localOnly {
		return c.local[src]
	}
	return src.Is4() || !src.IsLinkLocalUnicast()
}

// delivers never takes an IPv4-mapped address outside the overlay: no
// network routes one.
func (c *compiled) delivers(e *Egress, dst netip.Addr) bool {
	if c.local[dst] {
		return true
	}
	if !c.forward[e] || dst.Is4In6() {
		return false
	}
	_, inOverlay := c.overlay.lookup(dst)
	return !inOverlay
}

func (r *Router) compile(t Table) (*compiled, error) {
	c := &compiled{local: make(map[netip.Addr]bool, len(t.Local)), forward: make(map[*Egress]bool, len(t.Forward)), reflect: t.ReflectLocal, localOnly: t.LocalSourcesOnly, way: t.Way}
	for _, e := range t.Forward {
		if e == nil || e.r != r {
			return nil, fmt.Errorf("router: forwarding egress of another router")
		}
		c.forward[e] = true
	}
	for _, a := range t.Local {
		if !a.IsValid() || a.Zone() != "" || a.Is4In6() {
			return nil, fmt.Errorf("router: local address %s", a)
		}
		c.local[a] = true
	}
	for _, p := range t.Overlay {
		if err := c.overlay.add(p, nil); err != nil {
			return nil, fmt.Errorf("router: overlay network: %w", err)
		}
	}
	for _, list := range []struct {
		what   string
		routes []Route
		into   *lpm
	}{{"peer route", t.Peers, &c.peers}, {"rule", t.Rules, &c.rules}} {
		for _, rt := range list.routes {
			e := rt.Egress
			switch {
			case rt.Direct && e != nil:
				return nil, fmt.Errorf("router: %s %s: direct, with egress %q", list.what, rt.Prefix, e.name)
			case rt.Direct:
				e = direct
			case e != nil && e.r != r:
				return nil, fmt.Errorf("router: %s %s: egress %q belongs to another router", list.what, rt.Prefix, e.name)
			}
			if err := list.into.add(rt.Prefix, e); err != nil {
				return nil, fmt.Errorf("router: %s: %w", list.what, err)
			}
		}
	}
	return c, nil
}

// classify: ok is false when nothing routes dst; a nil e with ok blocks it.
func (c *compiled) classify(dst netip.Addr) (e *Egress, ok bool) {
	// Tables hold IPv4 only as IPv4, so ::/0 never swallows a mapped address.
	dst = dst.Unmap()
	if _, inOverlay := c.overlay.lookup(dst); inOverlay {
		return c.peers.lookup(dst)
	}
	return c.rules.lookup(dst)
}

// lpm is a longest-prefix-match table: one map per prefix length in use,
// at most 33 or 129 lookups and usually a handful. A trie can replace it if
// rule tables with many lengths make it matter.
type lpm struct {
	v4, v6 lengths
}

type lengths struct {
	bits     []int // descending
	prefixes map[netip.Prefix]*Egress
}

func (l *lpm) add(p netip.Prefix, e *Egress) error {
	switch {
	case !p.IsValid():
		return fmt.Errorf("invalid prefix %s", p)
	case p.Addr().Zone() != "":
		return fmt.Errorf("prefix %s has a zone", p)
	case p.Addr().Is4In6():
		return fmt.Errorf("prefix %s: IPv4-mapped IPv6 never matches; use the IPv4 prefix", p)
	}
	p = p.Masked()
	f := &l.v6
	if p.Addr().Is4() {
		f = &l.v4
	}
	if f.prefixes == nil {
		f.prefixes = make(map[netip.Prefix]*Egress)
	}
	if _, dup := f.prefixes[p]; dup {
		return fmt.Errorf("prefix %s routed twice", p)
	}
	f.prefixes[p] = e
	if i, found := slices.BinarySearchFunc(f.bits, p.Bits(), func(a, b int) int { return b - a }); !found {
		f.bits = slices.Insert(f.bits, i, p.Bits())
	}
	return nil
}

func (l *lpm) lookup(a netip.Addr) (*Egress, bool) {
	f := &l.v6
	if a.Is4() {
		f = &l.v4
	}
	for _, bits := range f.bits {
		p, _ := a.Prefix(bits)
		if e, ok := f.prefixes[p]; ok {
			return e, true
		}
	}
	return nil, false
}
