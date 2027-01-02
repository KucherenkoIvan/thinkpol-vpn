package netcfg

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"time"
)

var (
	// ErrConflict means applying the config would change or remove an address
	// or route this configurator doesn't own; nothing foreign is ever touched.
	ErrConflict       = errors.New("netcfg: conflicts with configuration not owned by thinkpol")
	ErrNoDefaultRoute = errors.New("netcfg: no default route")
	ErrClosed         = errors.New("netcfg: configurator closed")
	// ErrBusy: a configurator of the same owner is alive in the same network
	// namespace.
	ErrBusy = errors.New("netcfg: a configurator of this owner is already alive in the namespace")
)

// Owner is who a configurator configures for. Each has its own identity on the
// OS and at most one live configurator per network namespace, so a new one
// knows the routes with its identity are its dead predecessor's.
type Owner int

const (
	// OwnerOverlay is the data plane's: the TUN's addresses and the overlay
	// routes.
	OwnerOverlay Owner = iota + 1
	// OwnerSupervisor is a server supervisor's plumbing: the veth ends and
	// their routes, in the root namespace and in each space's.
	OwnerSupervisor
	// OwnerRouteTable is route-table enforcement of routing rules: direct
	// prefixes and entry endpoints via the physical gateway, split defaults
	// into the TUN.
	OwnerRouteTable
	// OwnerSites is the ways of this process's own connections to direct sites (macOS):
	// apart from the route table's, as each comes with a connection, which waits for it.
	OwnerSites
)

var Owners = []Owner{OwnerOverlay, OwnerSupervisor, OwnerRouteTable, OwnerSites}

func (o Owner) String() string {
	switch o {
	case OwnerOverlay:
		return "overlay"
	case OwnerSupervisor:
		return "supervisor"
	case OwnerRouteTable:
		return "route-table"
	case OwnerSites:
		return "sites"
	}
	return fmt.Sprintf("Owner(%d)", int(o))
}

type Family int

const (
	IPv4 Family = 4
	IPv6 Family = 6
)

func (f Family) String() string {
	switch f {
	case IPv4:
		return "IPv4"
	case IPv6:
		return "IPv6"
	}
	return fmt.Sprintf("Family(%d)", int(f))
}

// FamilyOf counts 4in6 addresses as IPv6.
func FamilyOf(a netip.Addr) Family {
	if a.Is4() {
		return IPv4
	}
	return IPv6
}

// Config is the state Apply converges to, not a list of changes.
type Config struct {
	Interfaces []Interface
	Routes     []Route
	// Rules are policy routing rules (Linux only).
	Rules []Rule
	// NoMulticast takes Windows' own routes for multicast and 255.255.255.255 off
	// thinkpol's adapters, or puts them behind the others', and without it they are there
	// (Windows only).
	NoMulticast bool
}

// Interface is one existing interface: creating and deleting it is the owner's
// job, not netcfg's.
type Interface struct {
	Name string
	// Addrs carry their on-link prefix length. On Linux, removing an IPv4
	// address that is the primary one of its subnet also removes the subnet's
	// secondary addresses (unless promote_secondaries is set), so keep foreign
	// addresses out of an owned subnet.
	Addrs []netip.Prefix
	// MTU zero leaves the interface's MTU alone.
	MTU int
	// Up false leaves the interface's state alone.
	Up bool
}

// Route's identity is its table, destination, metric and scope; its type,
// gateway and interface are values.
type Route struct {
	Dst netip.Prefix
	// Gateway is in Dst's family; the zero Addr makes the route on-link.
	Gateway netip.Addr
	// Interface is optional with a Gateway: the OS picks the one that reaches
	// it.
	Interface string
	// Metric 0 is the OS default: 1024 for IPv6 on Linux, so 0 and 1024 are
	// the same route.
	Metric int
	// Table 0 is the main table. TableLocal is for an IPv6 group alone.
	Table int
	Type  RouteType
	// Scope limits the route to sockets bound to this interface (macOS
	// RTF_IFSCOPE). It never conflicts with an unscoped route to the same
	// destination. Linux refuses it.
	Scope string
}

type RouteType int

const (
	RouteUnicast RouteType = iota
	// RouteThrow ends the lookup in this table: the next policy rule decides.
	RouteThrow
	// RouteUnreachable drops what it matches and tells the sender. Behind a
	// route that may go (a TUN's), it keeps traffic from falling through.
	RouteUnreachable
)

func (t RouteType) String() string {
	switch t {
	case RouteUnicast:
		return "unicast"
	case RouteThrow:
		return "throw"
	case RouteUnreachable:
		return "unreachable"
	}
	return fmt.Sprintf("RouteType(%d)", int(t))
}

// Rule is a policy routing rule (Linux `ip rule`). A lookup that finds
// nothing, or a throw route, goes on to the next rule.
type Rule struct {
	Family Family
	// Priority orders rules, lower first: 1–32765, below the main table's
	// 32766.
	Priority int
	// Src and Dst are never a /0: leave one unset for every address.
	Src, Dst netip.Prefix
	// Proto, when non-zero, matches one IP protocol; SrcPort and DstPort are a
	// port of it.
	Proto            uint8
	SrcPort, DstPort uint16
	// UID, when non-zero, matches the packets of that user's own sockets.
	UID uint32
	// Oif also matches the kernel resolving the gateway of a route given with
	// this device.
	Oif string
	// Table 0 is the main table.
	Table int
	// Mark, when non-zero, matches only exactly this firewall mark.
	Mark   uint32
	Invert bool
	// SuppressDefaultRoutes ignores the table's /0 routes
	// (`suppress_prefixlength 0`).
	SuppressDefaultRoutes bool
}

func (r Rule) String() string {
	s := fmt.Sprintf("%v rule %d", r.Family, r.Priority)
	if r.Invert {
		s += " not"
	}
	n := len(s)
	if r.Src.IsValid() {
		s += " from " + r.Src.String()
	}
	if r.Dst.IsValid() {
		s += " to " + r.Dst.String()
	}
	if r.Oif != "" {
		s += " oif " + r.Oif
	}
	for _, sel := range []struct {
		name string
		v    uint32
	}{{"ipproto", uint32(r.Proto)}, {"sport", uint32(r.SrcPort)}, {"dport", uint32(r.DstPort)}, {"uid", r.UID}} {
		if sel.v != 0 {
			s += fmt.Sprintf(" %s %d", sel.name, sel.v)
		}
	}
	if r.Mark != 0 {
		s += fmt.Sprintf(" fwmark %#x", r.Mark)
	}
	if len(s) == n {
		s += " all"
	}
	s += fmt.Sprintf(" table %d", r.Table)
	if r.SuppressDefaultRoutes {
		s += " suppress_prefixlength 0"
	}
	return s
}

func (r Route) Family() Family { return FamilyOf(r.Dst.Addr()) }

func (r Route) String() string {
	s := r.Dst.String()
	if r.Type != RouteUnicast {
		s = r.Type.String() + " " + s
	}
	if r.Gateway.IsValid() {
		s += " via " + r.Gateway.String()
	}
	if r.Interface != "" {
		s += " dev " + r.Interface
	}
	if r.Metric != 0 {
		s += fmt.Sprintf(" metric %d", r.Metric)
	}
	if r.Table != 0 {
		s += fmt.Sprintf(" table %d", r.Table)
	}
	if r.Scope != "" {
		s += " scope " + r.Scope
	}
	return s
}

// Below minIPv6MTU the OS disables IPv6 on the interface.
const minIPv6MTU = 1280

func (c Config) Validate() error {
	if err := validateInterfaces(c.Interfaces); err != nil {
		return err
	}
	if err := validateRoutes(c.Routes); err != nil {
		return err
	}
	return validateRules(c.Rules)
}

func validateInterfaces(ifcs []Interface) error {
	names := make(map[string]bool, len(ifcs))
	for _, ifc := range ifcs {
		if ifc.Name == "" {
			return errors.New("netcfg: interface without a name")
		}
		if names[ifc.Name] {
			return fmt.Errorf("netcfg: interface %s listed twice", ifc.Name)
		}
		names[ifc.Name] = true
		if ifc.MTU < 0 {
			return fmt.Errorf("netcfg: %s: negative MTU %d", ifc.Name, ifc.MTU)
		}
		addrs := make(map[netip.Addr]bool, len(ifc.Addrs))
		for _, p := range ifc.Addrs {
			if !p.IsValid() || p.Addr().Zone() != "" {
				return fmt.Errorf("netcfg: %s: invalid address %v", ifc.Name, p)
			}
			if p.Addr().Is4In6() {
				return fmt.Errorf("netcfg: %s: 4in6 address %v, use the IPv4 form", ifc.Name, p)
			}
			if addrs[p.Addr()] {
				return fmt.Errorf("netcfg: %s: address %v listed twice", ifc.Name, p.Addr())
			}
			addrs[p.Addr()] = true
			if p.Addr().Is6() && ifc.MTU != 0 && ifc.MTU < minIPv6MTU {
				return fmt.Errorf("netcfg: %s: MTU %d is below IPv6's minimum %d", ifc.Name, ifc.MTU, minIPv6MTU)
			}
		}
	}
	return nil
}

func validateRoutes(rs []Route) error {
	type key struct {
		table, metric int
		dst           netip.Prefix
		scope         string
	}
	routes := make(map[key]bool, len(rs))
	for _, r := range rs {
		if err := validateRoute(r); err != nil {
			return err
		}
		k := key{r.Table, r.Metric, r.Dst, r.Scope}
		if routes[k] {
			return fmt.Errorf("netcfg: route %v listed twice", r)
		}
		routes[k] = true
	}
	return nil
}

func validateRoute(r Route) error {
	if !r.Dst.IsValid() || r.Dst != r.Dst.Masked() || r.Dst.Addr().Is4In6() {
		return fmt.Errorf("netcfg: route %v: destination must be a masked prefix", r)
	}
	if err := checkTable(r.Table); err != nil && (r.Table != TableLocal || !r.Dst.Addr().Is6() || !r.Dst.Addr().IsMulticast()) {
		return fmt.Errorf("netcfg: route %v: %w", r, err)
	}
	switch {
	case r.Type == RouteThrow || r.Type == RouteUnreachable:
		if r.Gateway.IsValid() || r.Interface != "" {
			return fmt.Errorf("netcfg: route %v: a %v route has no gateway or interface", r, r.Type)
		}
	case r.Type != RouteUnicast:
		return fmt.Errorf("netcfg: route %v: unknown type", r)
	case r.Gateway.IsValid():
		if FamilyOf(r.Gateway) != r.Family() || r.Gateway.Is4In6() {
			return fmt.Errorf("netcfg: route %v: gateway is not in the destination's family", r)
		}
		if r.Gateway.IsUnspecified() || r.Gateway.Zone() != "" {
			return fmt.Errorf("netcfg: route %v: unspecified or zoned gateway", r)
		}
		if r.Gateway.Is6() && r.Gateway.IsLinkLocalUnicast() && r.Interface == "" {
			return fmt.Errorf("netcfg: route %v: a link-local gateway needs an interface", r)
		}
	case r.Interface == "":
		return fmt.Errorf("netcfg: route %v: needs a gateway or an interface", r)
	}
	if r.Metric < 0 || uint64(r.Metric) > math.MaxUint32 {
		return fmt.Errorf("netcfg: route %v: metric out of range", r)
	}
	if r.Scope != "" && r.Type != RouteUnicast {
		return fmt.Errorf("netcfg: route %v: only a unicast route can be scoped", r)
	}
	return nil
}

func validateRules(rs []Rule) error {
	rules := make(map[Rule]bool, len(rs))
	for _, r := range rs {
		if r.Family != IPv4 && r.Family != IPv6 {
			return fmt.Errorf("netcfg: rule %v: unknown family", r)
		}
		if r.Priority < 1 || r.Priority > maxRulePriority {
			return fmt.Errorf("netcfg: rule %v: priority out of 1–%d", r, maxRulePriority)
		}
		if err := checkTable(r.Table); err != nil {
			return fmt.Errorf("netcfg: rule %v: %w", r, err)
		}
		for _, p := range []netip.Prefix{r.Src, r.Dst} {
			if p.IsValid() && (p != p.Masked() || FamilyOf(p.Addr()) != r.Family || p.Addr().Is4In6()) {
				return fmt.Errorf("netcfg: rule %v: %v must be a masked prefix of the rule's family", r, p)
			}
			// The kernel keeps no address for a /0, so the rule would not read
			// back as added.
			if p.IsValid() && p.Bits() == 0 {
				return fmt.Errorf("netcfg: rule %v: a /0 is every address; leave it unset", r)
			}
		}
		if r.Proto == 0 && (r.SrcPort != 0 || r.DstPort != 0) {
			return fmt.Errorf("netcfg: rule %v: a port needs its protocol", r)
		}
		if rules[r] {
			return fmt.Errorf("netcfg: rule %v listed twice", r)
		}
		rules[r] = true
	}
	return nil
}

// maxRulePriority keeps rules ahead of the main table's (32766).
const maxRulePriority = 32765

// The tables Linux reserves; a Route or Rule names main as 0.
const (
	tableDefault = 253
	tableMain    = 254
	// TableLocal is where Linux looks first, and has each interface's route for IPv6's
	// groups, with metric 256.
	TableLocal = 255
)

func checkTable(t int) error {
	if t < 0 || uint64(t) > math.MaxUint32 || t == tableDefault || t == tableMain || t == TableLocal {
		return fmt.Errorf("table %d is not 0 (main) or one of 1–252, 256 and up", t)
	}
	return nil
}

// ConnectedRoutes are the network's two halves, which netcfg routes into a
// point-to-point interface (macOS's utun). Linux's kernel routes the whole
// network itself.
func ConnectedRoutes(network netip.Prefix) []netip.Prefix {
	network = network.Masked()
	if network.Bits() >= network.Addr().BitLen() {
		return []netip.Prefix{network}
	}
	lo := netip.PrefixFrom(network.Addr(), network.Bits()+1)
	b := network.Addr().AsSlice()
	b[network.Bits()/8] |= 0x80 >> (network.Bits() % 8)
	hi, _ := netip.AddrFromSlice(b)
	return []netip.Prefix{lo, netip.PrefixFrom(hi, network.Bits()+1)}
}

// Clear removes what a dead configurator of owner left, on macOS its record
// included. ErrBusy while one is alive; errors.ErrUnsupported where this OS
// has no adapter for owner. A failed clear still frees the owner's place.
func Clear(owner Owner) error {
	return ClearWith(func() (Configurator, error) { return New(owner) }, nil)
}

// ClearWith runs held (nil: nothing) while it holds the owner's place, for
// what else the owner left that only its place makes safe to touch. Nothing
// runs when open fails: the place may be a live owner's.
func ClearWith(open func() (Configurator, error), held func() error) error {
	c, err := open()
	if err != nil {
		return err
	}
	var herr error
	if held != nil {
		herr = held()
	}
	return errors.Join(herr, c.Close())
}

type Survey struct {
	// OnLink are the main table's routes the OS made for interfaces'
	// addresses, both families.
	OnLink []netip.Prefix
	// Links include loopback.
	Links []Link
	// ForeignRules are the priorities of policy rules no owner added, but the
	// OS's own (0, 32766, 32767), on Linux.
	ForeignRules []int
	// Defaults are the usable default routes no owner added, at most one per
	// family (macOS, Windows).
	Defaults []Route
	// Physical are the routes PhysicalRoute chooses among (macOS): the first that
	// contains an address is its way.
	Physical []Route
	// Routes are the other main-table routes no owner added that may take
	// traffic ahead of routes into the TUN (macOS, Windows): another VPN's, a DHCP
	// server's classless routes, host routes. Linux's policy routing never
	// looks them up ahead of the tunnel.
	Routes []Route
	// Held are the destinations owners' routes must not take. On macOS, those
	// of every foreign unscoped route, whatever it does: a route's identity
	// there is its destination. On Linux, only the main table's foreign host
	// routes, whatever their metric. On Windows, those of the foreign routes
	// with a metric no higher than ours: they win, though ours can stand beside
	// them.
	Held []netip.Prefix
	// FullTunnels names the interfaces, but the default route's own, whose
	// routes take every address (Windows): another VPN's.
	FullTunnels []string
	// HeldScoped are the scoped routes of all but this owner (macOS), by destination and
	// Scope: what its own must not take.
	HeldScoped []Route
	// CorruptRecords are the owners' route records found corrupt in this boot
	// (macOS), set aside or still in place. The routes they named count as
	// foreign, so no other owner removes them.
	CorruptRecords []CorruptRecord
	// UnownedRoutes counts the routes carrying thinkpol's route flag that no
	// record names (macOS): a corrupt record's leftovers, or another
	// program's.
	UnownedRoutes int
}

// CorruptRecord's Modified is zero if it couldn't be read.
type CorruptRecord struct {
	Path, Reason string
	Modified     time.Time
}

type Link struct {
	Name string
	// Up says the interface is administratively up.
	Up bool
}

// Configurator applies a Config to the OS for one Owner and owns what it adds.
// The contract, on every OS:
//   - Apply compares cfg against what is actually there, not against what
//     it did before, so it also adds back what someone else removed and
//     removes a dead predecessor's leftovers.
//   - Re-applying the same config changes nothing: Watch reports Apply's own
//     deletes too, so an Apply that always deletes would call for itself
//     forever.
//   - Apply is all or nothing: when it fails, everything it changed is
//     undone.
//   - Only owned state is ever changed or removed. An address that already
//     exists is used but not owned. MTU and link state are restored, unless
//     someone changed them again since.
//   - Close frees the owner's place whether it succeeds or fails. Routes
//     and rules it leaves stay the owner's, for its next configurator;
//     addresses and interface changes it couldn't undo are forgotten.
//
// Methods are safe for concurrent use.
type Configurator interface {
	Apply(ctx context.Context, cfg Config) error
	// DefaultRoute is the usable default route that no configurator owns,
	// preferring the lowest metric: the physical gateway.
	DefaultRoute(ctx context.Context, f Family) (Route, error)
	// Watch reports, coalesced, changes that may call for an Apply, this
	// owner's deleted routes and rules included, whoever deleted them. The
	// channel closes when ctx ends or watching fails. An adapter that can't
	// watch returns errors.ErrUnsupported: the caller then only re-applies on
	// a timer.
	Watch(ctx context.Context) (<-chan struct{}, error)
	Survey(ctx context.Context) (Survey, error)
	Close() error
}
