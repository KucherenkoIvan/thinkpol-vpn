package dataplane

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/wg"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const (
	// DefaultLinkMTU is the MTU assumed for the network under a link of a
	// stream transport, and of a datagram transport without a default of
	// its own (transport.LinkMTUDefaulter).
	DefaultLinkMTU = 1500
	// Every IPv4 host must take 576-byte packets.
	MinOverlayMTU = path.MinOverlayMTU
	// Below IPv6's minimum link MTU the overlay carries IPv4 only.
	MinIPv6MTU = 1280
	// MinLinkMTU is an unshaped link's. A shaped one needs more; one that
	// doesn't get it is skipped.
	MinLinkMTU = linksettings.MinLinkMTU
	// An IPv6 header (the larger family, whatever the endpoint's) and UDP.
	linkHeaders = 40 + 8
)

var (
	// ErrMTUTooSmall: not even the transports' unshaped budget leaves
	// MinOverlayMTU for the overlay.
	ErrMTUTooSmall   = errors.New("dataplane: overlay MTU below the minimum")
	ErrIPv6MTU       = errors.New("overlay MTU below IPv6's minimum of 1280")
	ErrNoIPv6Address = errors.New("no usable overlay IPv6 address")
)

type IPv6Off string

const (
	IPv6OffMTU       IPv6Off = "mtu_below_1280"
	IPv6OffNoAddress IPv6Off = "no_ipv6_address"
	IPv6OffOther     IPv6Off = "other"
)

func ipv6OffCode(err error) IPv6Off {
	switch {
	case errors.Is(err, ErrIPv6MTU):
		return IPv6OffMTU
	case errors.Is(err, ErrNoIPv6Address):
		return IPv6OffNoAddress
	}
	return IPv6OffOther
}

// LinkBudgets are the overlay MTUs a node's links allow
// (docs/design/transports.md "MTU"). Links are budgeted as IPv6 whatever the
// family of their endpoint, so the two ends of a link agree: 1280 for unshaped
// udp on its default of 1460, 1370 for reality on 1500.
type LinkBudgets struct {
	// By adjacent node, then by endpoint in the path table's order.
	Dialed map[path.NodeID][]int
	// By transport, then by adjacent node.
	Accepted map[string]map[path.NodeID]int

	reg *transport.Registry
	max int // the section's MaxOverlayMTU
	// networks are the transports' network MTUs these budgets were made with.
	networks map[string]int
}

func newLinkBudgets(reg *transport.Registry) LinkBudgets {
	return LinkBudgets{Dialed: make(map[path.NodeID][]int), Accepted: make(map[string]map[path.NodeID]int), reg: reg, networks: networkMTUs(reg)}
}

func networkMTUs(reg *transport.Registry) map[string]int {
	mtus := map[string]int{}
	for _, name := range reg.Names() {
		t, _ := reg.Get(name)
		mtus[name] = networkMTU(t, 0)
	}
	return mtus
}

// outdated: a transport that is a program of its own said since how large a packet it
// carries.
func (b LinkBudgets) outdated() bool {
	return !maps.Equal(b.networks, networkMTUs(b.reg))
}

// Initial is the overlay MTU while no link carries traffic.
func (b LinkBudgets) Initial() int {
	mtu := -1
	use := func(m int) {
		if mtu < 0 || m < mtu {
			mtu = m
		}
	}
	for _, eps := range b.Dialed {
		use(eps[0])
	}
	for _, byNode := range b.Accepted {
		for _, m := range byNode {
			use(m)
		}
	}
	if mtu < 0 {
		for _, name := range b.reg.Names() {
			m, _ := b.budget(name, transport.Shaping{}, 0)
			use(m)
		}
	}
	return b.capped(mtu)
}

func (b LinkBudgets) capped(mtu int) int {
	if b.max > 0 {
		return min(mtu, b.max)
	}
	return mtu
}

// of returns false for a link the section doesn't have (any more).
func (b LinkBudgets) of(node path.NodeID, l path.LinkStatus) (int, bool) {
	if l.Dialed {
		eps := b.Dialed[node]
		if l.Endpoint < 0 || l.Endpoint >= len(eps) {
			return 0, false
		}
		return eps[l.Endpoint], true
	}
	m, ok := b.Accepted[l.Transport][node]
	return m, ok
}

// Links that carry no traffic don't count: one just dialed, or left open beside
// its replacement.
func (b LinkBudgets) upMTU(nbs []path.NeighborStatus) (int, bool) {
	mtu, ok := 0, false
	for _, nb := range nbs {
		for _, l := range nb.Links {
			if !l.Up || !l.Active {
				continue
			}
			if m, known := b.of(nb.Node, l); known && (!ok || m < mtu) {
				mtu, ok = m, true
			}
		}
	}
	return b.capped(mtu), ok
}

// networkMTU includes the IP header, in IPv6 terms (the docs' link_mtu): 20
// bytes more than the IPv4 path MTU a ping measures on the same network. TCP
// segments a stream transport's packets to fit the path, so no setting applies
// to it.
func networkMTU(t transport.Transport, fromMap int) int {
	if t.Network() != "udp" {
		return DefaultLinkMTU
	}
	mtu := DefaultLinkMTU
	if d, ok := t.(transport.LinkMTUDefaulter); ok {
		mtu = d.DefaultLinkMTU()
	}
	if fromMap > 0 {
		mtu = fromMap
	}
	if l, ok := t.(transport.SendMTULimiter); ok && l.MaxSendMTU() > 0 {
		mtu = min(mtu, l.MaxSendMTU())
	}
	return mtu
}

// fromMap 0 means the map sets none.
func (b LinkBudgets) budget(name string, s transport.Shaping, fromMap int) (int, bool) {
	t, ok := b.reg.Get(name)
	if !ok {
		return 0, false
	}
	return OverlayBudget(t, s, fromMap), true
}

// OverlayBudget is the overlay MTU one link leaves; fromMap is its link_mtu, 0
// for none.
func OverlayBudget(t transport.Transport, s transport.Shaping, fromMap int) int {
	return path.MessageBudget(t, s, networkMTU(t, fromMap)-linkHeaders) - wg.Overhead
}

// A link that leaves less than MinOverlayMTU is dropped rather than holding
// the node back: the rest of the section still applies, revocations included.
func (b *LinkBudgets) budgetAndDropTooSmall(pc *PathConfig, in *InboundConfig) {
	if pc != nil {
		b.budgetDialed(pc)
	}
	if in != nil {
		b.budgetAccepted(in)
	}
}

func (b *LinkBudgets) budgetDialed(pc *PathConfig) {
	links := pc.Table.Links[:0]
	for _, l := range pc.Table.Links {
		mtus := pc.LinkMTU[l.Node]
		eps := l.Endpoints[:0]
		var kept, budgets []int
		for i, e := range l.Endpoints {
			fromMap := 0
			if i < len(mtus) {
				fromMap = mtus[i]
			}
			m, ok := b.budget(e.Transport, e.Config.Shaping, fromMap)
			if !ok || m < MinOverlayMTU {
				pc.Skipped = append(pc.Skipped, skipOf(netmap.NodeID(l.Node), ItemEndpoint, ReasonMTUTooSmall,
					fmt.Errorf("%s endpoint leaves %d bytes for the overlay", e.Transport, m)))
				continue
			}
			eps = append(eps, e)
			kept = append(kept, fromMap)
			budgets = append(budgets, m)
		}
		if len(eps) == 0 {
			pc.Skipped = append(pc.Skipped, skipOf(netmap.NodeID(l.Node), ItemLink, ReasonMTUTooSmall, nil))
			delete(pc.LinkMTU, l.Node)
			continue
		}
		l.Endpoints = eps
		if mtus != nil {
			pc.LinkMTU[l.Node] = kept
		}
		links = append(links, l)
		b.Dialed[l.Node] = budgets
	}
	pc.Table.Links = links
}

func (b *LinkBudgets) budgetAccepted(in *InboundConfig) {
	for name, pls := range in.Links {
		kept := pls[:0]
		for _, pl := range pls {
			node := path.NodeID(pl.Peer.Node)
			m, ok := b.budget(name, pl.Shaping, in.LinkMTU[name][pl.Peer.Node])
			if !ok || m < MinOverlayMTU {
				in.Skipped = append(in.Skipped, skipOf(netmap.NodeID(pl.Peer.Node), ItemInbound, ReasonMTUTooSmall,
					fmt.Errorf("%s link leaves %d bytes for the overlay", name, m)))
				continue
			}
			if b.Accepted[name] == nil {
				b.Accepted[name] = make(map[path.NodeID]int)
			}
			if prev, dup := b.Accepted[name][node]; !dup || m < prev {
				b.Accepted[name][node] = m
			}
			kept = append(kept, pl)
		}
		in.Links[name] = kept
	}
}

type OverlayConfig struct {
	// Addrs have the length of their network, for the TUN.
	Addrs []netip.Prefix
	// Local are the same addresses: the only destinations WireGuard may deliver
	// to.
	Local []netip.Addr
	// Networks are here carried or not: the router decides every destination
	// inside them by peers alone.
	Networks []netip.Prefix
	MTU      int
	// IPv6Off is nil while the overlay carries IPv6.
	IPv6Off error
	Peers   []OverlayPeer
	Skipped []SkipDetail
}

type OverlayPeer struct {
	ID  netmap.NodeID
	Key netmap.WireGuardKey
	// Only of the families the overlay carries.
	Addresses []netip.Addr
	// Hears is [netmap.Peer]'s.
	Hears bool
}

// OverlayConfigFrom skips peers that can't be configured safely: the map's
// reader leaves a section's peers unchecked against each other, and WireGuard
// silently moves an allowed IP shared by two peers to the last one.
func OverlayConfigFrom(s netmap.Section, own netmap.WireGuardKey, mtu int) (OverlayConfig, error) {
	c, err := nodeOverlay(s.Node, mtu)
	if err != nil {
		return OverlayConfig{}, err
	}
	var candidates []OverlayPeer
	for _, p := range s.Peers {
		op, skip, ok := c.peer(p, s.Node, own)
		if !ok {
			c.Skipped = append(c.Skipped, skip)
			continue
		}
		candidates = append(candidates, op)
	}
	c.addUnclaimed(candidates)
	return c, nil
}

func nodeOverlay(n netmap.NodeSettings, mtu int) (OverlayConfig, error) {
	if mtu < MinOverlayMTU {
		return OverlayConfig{}, fmt.Errorf("%w: %d, less than %d", ErrMTUTooSmall, mtu, MinOverlayMTU)
	}
	c := OverlayConfig{MTU: mtu}
	if !usable(n.IPv4, n.IPv4Network, true) {
		return OverlayConfig{}, errors.New("dataplane: no usable overlay IPv4 address")
	}
	c.Addrs = append(c.Addrs, netip.PrefixFrom(n.IPv4, n.IPv4Network.Bits()))
	c.Local = append(c.Local, n.IPv4)
	c.Networks = append(c.Networks, n.IPv4Network.Masked())
	if v6 := n.IPv6Network; v6.IsValid() && v6.Addr().Is6() && !v6.Addr().Is4In6() && v6.Addr().Zone() == "" {
		c.Networks = append(c.Networks, v6.Masked())
	}
	switch {
	case mtu < MinIPv6MTU:
		c.IPv6Off = ErrIPv6MTU
	case !usable(n.IPv6, n.IPv6Network, false):
		c.IPv6Off = ErrNoIPv6Address
	default:
		c.Addrs = append(c.Addrs, netip.PrefixFrom(n.IPv6, n.IPv6Network.Bits()))
		c.Local = append(c.Local, n.IPv6)
	}
	return c, nil
}

func (c *OverlayConfig) peer(p netmap.Peer, n netmap.NodeSettings, own netmap.WireGuardKey) (OverlayPeer, SkipDetail, bool) {
	skip := func(reason Reason, err error) (OverlayPeer, SkipDetail, bool) {
		return OverlayPeer{}, skipOf(p.ID, ItemPeer, reason, err), false
	}
	switch {
	case p.ID.IsZero() || p.ID == n.ID:
		return skip(ReasonNotANode, nil)
	case p.WireGuardKey.IsZero():
		return skip(ReasonZeroKey, nil)
	case p.WireGuardKey == own:
		return skip(ReasonOwnKey, nil)
	}
	op := OverlayPeer{ID: p.ID, Key: p.WireGuardKey, Hears: p.Hears}
	for _, a := range p.Addresses {
		switch {
		case a.IsValid() && a.Is6() && !a.Is4In6() && c.IPv6Off != nil:
			continue // the overlay doesn't carry it
		case !a.IsValid() || a.Zone() != "" || !c.inOverlay(a):
			return skip(ReasonOutsideOverlay, fmt.Errorf("address %s", a))
		case a == n.IPv4 || a == n.IPv6:
			return skip(ReasonOwnAddress, fmt.Errorf("address %s", a))
		}
		op.Addresses = append(op.Addresses, a)
	}
	if len(op.Addresses) == 0 {
		return skip(ReasonNoAddress, nil)
	}
	return op, SkipDetail{}, true
}

func (c *OverlayConfig) hearers() (out []router.Hearer) {
	for _, p := range c.Peers {
		if h := hearerOf(p.Addresses); p.Hears && h.V4.IsValid() {
			out = append(out, h)
		}
	}
	return out
}

func (c *OverlayConfig) inOverlay(a netip.Addr) bool {
	for _, p := range c.Networks {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// addUnclaimed skips every claimant of a shared key or address: either might
// be the wrong one.
func (c *OverlayConfig) addUnclaimed(candidates []OverlayPeer) {
	keys := make(map[netmap.WireGuardKey]int)
	claims := make(map[netip.Addr]int)
	for _, op := range candidates {
		keys[op.Key]++
		for _, a := range op.Addresses {
			claims[a]++
		}
	}
	for _, op := range candidates {
		if keys[op.Key] > 1 {
			c.Skipped = append(c.Skipped, skipOf(op.ID, ItemPeer, ReasonKeyClaimed, fmt.Errorf("key %s", op.Key)))
			continue
		}
		shared := false
		for _, a := range op.Addresses {
			if claims[a] > 1 {
				c.Skipped = append(c.Skipped, skipOf(op.ID, ItemPeer, ReasonAddressClaimed, fmt.Errorf("address %s", a)))
				shared = true
				break
			}
		}
		if !shared {
			c.Peers = append(c.Peers, op)
		}
	}
}

func usable(a netip.Addr, network netip.Prefix, v4 bool) bool {
	return a.IsValid() && network.IsValid() && a.Is4() == v4 && network.Addr().Is4() == v4 &&
		a.Zone() == "" && network.Contains(a)
}
