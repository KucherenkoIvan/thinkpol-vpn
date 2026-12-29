package router

import (
	"encoding/binary"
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
	// Outlet, if set, gets instead what the peers send to destinations outside the overlay,
	// and to a Local address's DNS port, where the exit's resolver answers. It never waits,
	// and gives the answers to Router.Answer.
	Outlet func(bufs [][]byte, offset int)
	// ExitOnly are the addresses of the peers that only go out through this node. Between
	// them and a Local address pass connections to NodePort alone, to this node only while
	// Listens says that thinkpol has the port at that address: another program may.
	ExitOnly []netip.Addr
	NodePort uint16
	Listens  func(netip.Addr) bool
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
	// Named are the egresses that Router.Send knows.
	Named map[string]*Egress
}

type compiled struct {
	overlay, peers, rules lpm
	local                 map[netip.Addr]bool
	forward               map[*Egress]bool
	outlet                func(bufs [][]byte, offset int)
	exitOnly              map[netip.Addr]bool
	nodePort              uint16
	listens               func(netip.Addr) bool
	reflect, localOnly    bool
	named                 map[string]*Egress
}

// sendsFrom keeps back sources WireGuard's peers would drop anyway.
func (c *compiled) sendsFrom(src netip.Addr) bool {
	if c.localOnly {
		return c.local[src]
	}
	return src.Is4() || !src.IsLinkLocalUnicast()
}

// keepsApart: the packet is between the node itself and a peer that only goes out through
// it, and is neither to thinkpol's port nor an answer from there.
func (c *compiled) keepsApart(src, dst netip.Addr, p []byte) bool {
	in, out := c.exitOnly[src] && c.local[dst], c.exitOnly[dst] && c.local[src]
	if !in && !out {
		return false
	}
	from, to, opens, ok := tcpPorts(p)
	asks := to == c.nodePort && (out || c.listens != nil && c.listens(dst))
	return !ok || !asks && (from != c.nodePort || opens)
}

// tcpPorts is not ok for what isn't TCP, and for a fragment. opens: it answers nothing, as
// a connection's first packet.
func tcpPorts(p []byte) (from, to uint16, opens, ok bool) {
	const tcp, ack = 6, 0x10
	head, protocol := 40, p[6]
	if p[0]>>4 == 4 {
		if binary.BigEndian.Uint16(p[6:])&0x3fff != 0 {
			return 0, 0, false, false
		}
		head, protocol = int(p[0]&15)*4, p[9]
	}
	if protocol != tcp || len(p) < head+20 {
		return 0, 0, false, false
	}
	t := p[head:]
	return binary.BigEndian.Uint16(t), binary.BigEndian.Uint16(t[2:]), t[13]&ack == 0, true
}

const dnsPort = 53

// portAt is the sender's port for i 0 and the receiver's for 2, and 0 for what isn't TCP or
// UDP, and for a fragment.
func portAt(p []byte, i int) uint16 {
	const tcp, udp = 6, 17
	head, protocol := 40, p[6]
	if p[0]>>4 == 4 {
		if binary.BigEndian.Uint16(p[6:])&0x3fff != 0 {
			return 0
		}
		head, protocol = int(p[0]&15)*4, p[9]
	}
	if protocol != tcp && protocol != udp || len(p) < head+4 {
		return 0
	}
	return binary.BigEndian.Uint16(p[head+i:])
}

// leaves is whether the outlet gets the packet. An exit's own packets have addresses that no
// peer has.
func (c *compiled) leaves(e *Egress, p []byte) bool {
	src, dst, ok := addresses(p)
	if !ok || dst.Is4In6() {
		return false
	}
	if of, known := c.peers.lookup(src); !known || of != e {
		return false
	}
	if c.local[dst] {
		return portAt(p, 2) == dnsPort
	}
	_, inOverlay := c.overlay.lookup(dst)
	return !inOverlay
}

// delivers never takes an IPv4-mapped address outside the overlay: no
// network routes one.
func (c *compiled) delivers(e *Egress, p []byte) bool {
	src, dst, ok := addresses(p)
	if !ok || c.keepsApart(src, dst, p) {
		return false
	}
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
	c := &compiled{local: make(map[netip.Addr]bool, len(t.Local)), forward: make(map[*Egress]bool, len(t.Forward)), outlet: t.Outlet, exitOnly: make(map[netip.Addr]bool, len(t.ExitOnly)), nodePort: t.NodePort, listens: t.Listens, reflect: t.ReflectLocal, localOnly: t.LocalSourcesOnly, named: t.Named}
	for _, e := range t.Forward {
		if e == nil || e.r != r {
			return nil, fmt.Errorf("router: forwarding egress of another router")
		}
		c.forward[e] = true
	}
	for name, e := range t.Named {
		if e == nil || e.r != r {
			return nil, fmt.Errorf("router: egress %q of another router", name)
		}
	}
	for _, a := range t.Local {
		if !a.IsValid() || a.Zone() != "" || a.Is4In6() {
			return nil, fmt.Errorf("router: local address %s", a)
		}
		c.local[a] = true
	}
	for _, a := range t.ExitOnly {
		c.exitOnly[a] = true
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
