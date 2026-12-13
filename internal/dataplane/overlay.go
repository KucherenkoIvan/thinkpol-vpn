package dataplane

import (
	"errors"
	"fmt"
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/wg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

const (
	// DefaultLinkMTU is the MTU assumed for the network under a link of a
	// stream transport, and of a datagram transport without a default of
	// its own (transport.LinkMTUDefaulter).
	DefaultLinkMTU = 1500
	// MinOverlayMTU is the smallest overlay MTU a node runs with: every
	// IPv4 host must take 576-byte packets.
	MinOverlayMTU = path.MinOverlayMTU
	// MinIPv6MTU is IPv6's minimum link MTU; below it the overlay carries
	// IPv4 only.
	MinIPv6MTU = 1280
	// MinLinkMTU is the smallest link MTU a node or the map may set: the
	// one that leaves MinOverlayMTU on an unshaped udp link, the built-in
	// transport with the most overhead (overlay_test.go checks it). A
	// shaped link needs more; one that doesn't get it is skipped.
	MinLinkMTU = 756
	// linkHeaders is what a link's own packets carry under the transport:
	// an IPv6 header (the larger family, whatever the endpoint's) and UDP.
	linkHeaders = 40 + 8
)

var (
	// ErrMTUTooSmall: not even the transports' unshaped budget leaves
	// MinOverlayMTU for the overlay.
	ErrMTUTooSmall = errors.New("dataplane: overlay MTU below the minimum")
	// ErrIPv6MTU and ErrNoIPv6Address say why an overlay carries no IPv6.
	ErrIPv6MTU       = errors.New("overlay MTU below IPv6's minimum of 1280")
	ErrNoIPv6Address = errors.New("no usable overlay IPv6 address")
)

// IPv6Off says why an overlay carries no IPv6 (Status.IPv6Off): a code.
type IPv6Off string

const (
	IPv6OffMTU       IPv6Off = "mtu_below_1280"  // ErrIPv6MTU
	IPv6OffNoAddress IPv6Off = "no_ipv6_address" // ErrNoIPv6Address
	IPv6OffOther     IPv6Off = "other"           // any other reason
)

// ipv6OffCode is the code for err, why the overlay carries no IPv6.
func ipv6OffCode(err error) IPv6Off {
	switch {
	case errors.Is(err, ErrIPv6MTU):
		return IPv6OffMTU
	case errors.Is(err, ErrNoIPv6Address):
		return IPv6OffNoAddress
	}
	return IPv6OffOther
}

// LinkBudgets are the overlay MTUs a node's links allow: each link's
// WireGuard message budget (path.MessageBudget), with its own transport
// and shaping, on the network MTU under it (networkMTU), less WireGuard's
// overhead. Links are budgeted as IPv6 whatever the family of their
// endpoint, so the two ends of a link agree: 1280 for unshaped udp on its
// default of 1460, 1370 for reality on 1500. The engine runs the overlay
// at the smallest budget of the links that carry traffic (upMTU;
// docs/design/transports.md "MTU"); a relay drops and counts what is too
// long for its next link (path.Counters.TooLarge).
type LinkBudgets struct {
	// Dialed are by adjacent node, then by endpoint, in the path table's
	// order.
	Dialed map[path.NodeID][]int
	// Accepted are by transport, then by adjacent node.
	Accepted map[string]map[path.NodeID]int

	reg     *transport.Registry
	nodeMTU int // EngineConfig.LinkMTU
}

func newLinkBudgets(reg *transport.Registry, nodeMTU int) LinkBudgets {
	return LinkBudgets{Dialed: make(map[path.NodeID][]int), Accepted: make(map[string]map[path.NodeID]int), reg: reg, nodeMTU: nodeMTU}
}

// Initial is the overlay MTU while no link carries traffic: the smallest
// budget of the first endpoint of every link dialed and of every link
// accepted; with neither, of the registry's transports, unshaped.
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
	return mtu
}

// of is the budget of an adjacent node's link; false for a link the
// section doesn't have (any more).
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

// upMTU is the smallest budget of the links in nbs that carry traffic:
// each neighbor's active link, while it is up. A link on probation (a
// return to a preferred endpoint, not yet moved to) carries none, and
// doesn't count. False while no link of the section carries traffic.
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
	return mtu, ok
}

// networkMTU is the network MTU, IP header included, a link of t is
// budgeted on. For a datagram transport, whose packets the network must
// carry whole, it is the map's for the link (fromMap) and the node's own
// (EngineConfig.LinkMTU, and the transport's own cap,
// transport.SendMTULimiter), the smallest where several are set; else the
// transport's default (transport.LinkMTUDefaulter); else DefaultLinkMTU.
// It is in IPv6 terms (the docs' link_mtu): the largest IPv6 packet the
// network carries, which is 20 bytes more than the IPv4 path MTU a ping
// measures on it. A stream transport's packets TCP segments to fit the
// path, so neither setting applies to it: DefaultLinkMTU.
func networkMTU(t transport.Transport, fromMap, node int) int {
	if t.Network() != "udp" {
		return DefaultLinkMTU
	}
	if l, ok := t.(transport.SendMTULimiter); ok && l.MaxSendMTU() > 0 && (node == 0 || l.MaxSendMTU() < node) {
		node = l.MaxSendMTU()
	}
	switch {
	case fromMap > 0 && node > 0:
		return min(fromMap, node)
	case fromMap > 0:
		return fromMap
	case node > 0:
		return node
	}
	if d, ok := t.(transport.LinkMTUDefaulter); ok {
		return d.DefaultLinkMTU()
	}
	return DefaultLinkMTU
}

// budget is the overlay MTU a link of transport name with shaping s leaves
// on the map's network MTU fromMap (0: none); false for a transport the
// registry doesn't have.
func (b LinkBudgets) budget(name string, s transport.Shaping, fromMap int) (int, bool) {
	t, ok := b.reg.Get(name)
	if !ok {
		return 0, false
	}
	return path.MessageBudget(t, s, networkMTU(t, fromMap, b.nodeMTU)-linkHeaders) - wg.Overhead, true
}

// budgetAndDropTooSmall budgets the links of pc and in (either may be
// nil). An endpoint or an accepted link that leaves less than
// MinOverlayMTU is dropped from pc or in (skipped as ReasonMTUTooSmall)
// rather than holding the node back: the rest of the section still
// applies, revocations included.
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

// OverlayConfig is what the overlay takes from a node's section.
type OverlayConfig struct {
	// Addrs are the node's own overlay addresses the overlay carries, with
	// the length of their network, for the TUN.
	Addrs []netip.Prefix
	// Local are the same addresses: the only destinations WireGuard may
	// deliver to.
	Local []netip.Addr
	// Networks are the space's overlay networks, carried or not: the
	// router decides every destination inside them by peers alone.
	Networks []netip.Prefix
	MTU      int
	// IPv6Off says why the overlay carries no IPv6, when it doesn't
	// (ErrIPv6MTU, ErrNoIPv6Address).
	IPv6Off error
	Peers   []OverlayPeer
	// Skipped says what was left out of the section, and why.
	Skipped []SkipDetail
}

// OverlayPeer is a WireGuard peer on the overlay.
type OverlayPeer struct {
	ID  netmap.NodeID
	Key netmap.WireGuardKey
	// Addresses are the peer's overlay addresses, of the families the
	// overlay carries.
	Addresses []netip.Addr
}

// OverlayConfigFrom converts a node's section for the overlay, with own
// as the node's WireGuard public key and mtu its overlay MTU (OverlayMTU).
// It fails on an MTU below MinOverlayMTU and without a usable IPv4 overlay
// address. IPv6 is off below MinIPv6MTU or without a usable IPv6 address,
// and IPv6Off says so.
//
// The map's reader leaves a section's peers unchecked against each other,
// and WireGuard silently moves an allowed IP shared by two peers to the
// last one, so peers that can't be configured safely are skipped: those
// with the node's own or a zero key, an address outside the overlay
// networks or of the node itself, and every peer of a key or an address
// that two peers claim (either might be the wrong one).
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

// nodeOverlay is the overlay of node n at mtu, without its peers: the
// node's addresses and the overlay networks, IPv6 off when it can't run.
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

// peer is p as a peer of node n, whose WireGuard key is own, on c's
// overlay, with the addresses of the families c carries; or why it is
// skipped (false).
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
	op := OverlayPeer{ID: p.ID, Key: p.WireGuardKey}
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

func (c *OverlayConfig) inOverlay(a netip.Addr) bool {
	for _, p := range c.Networks {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// addUnclaimed adds the candidates whose key and addresses no other
// candidate claims, and skips the rest: either claimant might be the
// wrong one.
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

// usable reports whether a is an address of the right family inside
// network.
func usable(a netip.Addr, network netip.Prefix, v4 bool) bool {
	return a.IsValid() && network.IsValid() && a.Is4() == v4 && network.Addr().Is4() == v4 &&
		a.Zone() == "" && network.Contains(a)
}
