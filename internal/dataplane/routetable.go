package dataplane

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// RouteTable enforces the rules in the OS routing table (route-table
// mode): everything but the direct destinations and the links' endpoints
// into the TUN. Enforce puts w in place, all or nothing, and keeps trying
// the last w it was given while that fails; Close removes everything.
type RouteTable interface {
	Enforce(ctx context.Context, w RouteTableWant) error
	Status() RouteTableStatus
	Close() error
}

// RouteTableWant is what route-table enforcement puts in place.
type RouteTableWant struct {
	// TUN is the overlay interface: everything not direct goes there.
	TUN string
	// Overlay are the space's overlay networks, routed into the TUN ahead
	// of everything else.
	Overlay []netip.Prefix
	// Direct are the destinations that go around the tunnel, through the
	// physical default route (the rules' direct set). Nil is none.
	Direct *lists.Set
	// Bypass are the link endpoints: always around the tunnel, so links
	// never loop into it.
	Bypass []netip.Addr
	// IPv6 says the TUN carries IPv6. Without it IPv6 is unreachable but
	// for direct destinations and endpoints.
	IPv6 bool
	// Nodes are the other nodes' overlay addresses the map gives, inside
	// the overlay's networks: what a device that routes the overlay
	// alone takes into the TUN (the agent's choice).
	Nodes []netip.Addr
}

// RouteTableStatus is how route-table enforcement stands: numbers and
// codes only.
type RouteTableStatus struct {
	// Enforced says the OS routing table holds the rules now; false
	// without a RouteTable, before its first enforcement, and while
	// putting it (back) in place fails, which Error then says.
	Enforced bool
	Error    RouteTableError
	// GuardEnforced says the leak guard is in place (what routing can't
	// confine, interface-bound sockets); false without one, and while
	// applying it fails, which GuardError then says.
	GuardEnforced bool
	GuardError    RouteTableError
	// Routes is how many routes the tunnel's table holds, LastApply how
	// long putting the last change in place took, Reapplies how often it
	// was checked again, after any trigger (ReappliesBy).
	Routes    int
	LastApply time.Duration
	Reapplies uint64
	// ReappliesBy splits Reapplies by what triggered each; Events counts
	// the routing events the watcher was told of, by kind.
	ReappliesBy RouteTableTriggers
	Events      RouteTableEvents
	// RulesAhead counts other software's policy rules ahead of the
	// tunnel's (a mesh VPN's): they may route traffic around it.
	RulesAhead int
	// OverlayAhead counts foreign host routes over overlay addresses the
	// table can't outrank (macOS): those peers' traffic leaves in the
	// clear.
	OverlayAhead int
	// CorruptRecords counts the route records found corrupt in this boot
	// (macOS; the log names each and says why): the routes they named
	// count as foreign (an owner already running when its record went bad
	// still removes its own).
	CorruptRecords int
	// UnownedRoutes counts the routes with thinkpol's route flag that no
	// record names (macOS): with a corrupt record, its leftovers.
	UnownedRoutes int
}

// RouteTableTriggers counts the route table's re-applies by trigger:
// Change, a burst of routing events; Backstop, a minute without one;
// Retry, while putting it back or the leak guard failed; Resume, the check
// after each new enforcement; Guard, the leak guard's own event or its
// watch subscribed again (the guard alone is put back).
type RouteTableTriggers struct {
	Change, Backstop, Retry, Resume, Guard uint64
}

// RouteTableEvents counts the routing events the route table's watcher
// was told of, each before a burst is coalesced: Links, an interface came,
// went or changed flags; Addresses, an address came or went (macOS);
// Routes, a route of other software's (or the kernel's) it watches
// changed; OwnRoutes, a route of thinkpol's went or (macOS) changed,
// by its own write or other software's; Rules, a rule of its own changed
// (Linux); Lost, events assumed to matter unseen: the kernel dropped them
// or (macOS) a read couldn't be parsed.
type RouteTableEvents struct {
	Links, Addresses, Routes, OwnRoutes, Rules, Lost uint64
}

// RouteTableError says what is wrong with the OS routing table or its
// leak guard (RouteTableStatus): a code; the log has the detail.
type RouteTableError string

const (
	RouteTableApplyFailed   RouteTableError = "apply_failed"   // putting the rules in place failed
	RouteTableReapplyFailed RouteTableError = "reapply_failed" // putting them back failed
	RouteTableUnsupported   RouteTableError = "unsupported"    // the OS can't hold them
	RouteTableTUNDown       RouteTableError = "tun_down"       // the TUN is down: traffic is blocked
	RouteTableGuardFailed   RouteTableError = "guard_failed"   // applying the leak guard failed
	// RouteTableGuardUnsupported: the OS can't hold the leak guard;
	// interface-bound sockets aren't confined.
	RouteTableGuardUnsupported RouteTableError = "guard_unsupported"
)

// endpointsOf are the addresses the node dials its links on.
func endpointsOf(pc PathConfig) []netip.Addr {
	var out []netip.Addr
	for _, l := range pc.Table.Links {
		for _, ep := range l.Endpoints {
			if ap, err := netip.ParseAddrPort(ep.Address); err == nil {
				out = append(out, ap.Addr().Unmap())
			}
		}
	}
	slices.SortFunc(out, func(a, b netip.Addr) int { return a.Compare(b) })
	return slices.Compact(out)
}

// osRoutes is the engine's side of the OS routing table: its RouteTable
// (nil leaves the OS routing alone) and the last Want it was given. It
// keeps one order: the direct routes shrink before the router's table
// changes and grow after (around), so a destination the rules stop
// sending direct never leaves in the clear meanwhile.
type osRoutes struct {
	table RouteTable
	want  *RouteTableWant
	// mu is the engine's, let go while the table changes; warn logs.
	mu   *sync.Mutex
	warn func(msg string, err error)
}

// around changes the router's table (change, failing at the step it
// returns) between shrinking the OS table's direct routes to what direct
// keeps and putting want in place, read once change is done. trace (nil:
// none) marks the shrink and the growth, where there is a route table.
func (o *osRoutes) around(ctx context.Context, direct *lists.Set, change func() (Step, error), want func() RouteTableWant, trace *applyTrace) (Step, error) {
	shrinkErr := o.shrink(ctx, direct)
	if o.table != nil {
		trace.mark(StepRouteTableShrink, shrinkErr)
	}
	if step, err := change(); err != nil {
		return step, err
	}
	err := o.grow(ctx, want(), shrinkErr)
	if o.table != nil {
		trace.mark(StepRouteTable, err)
	}
	if err != nil {
		return StepRouteTable, err
	}
	return "", nil
}

// shrink takes out of the OS routing table the direct prefixes direct no
// longer holds. If that fails it falls back to nothing direct (everything
// into the TUN, where the router drops what it calls direct): fail
// closed. What is still wrong is returned, for grow.
func (o *osRoutes) shrink(ctx context.Context, direct *lists.Set) error {
	if o.table == nil || o.want == nil {
		return nil
	}
	old := o.want.Direct
	if old.Minus(direct).IsEmpty() {
		return nil
	}
	w := *o.want
	w.Direct = old.Intersect(direct)
	err := o.enforce(ctx, w)
	if err == nil {
		o.want = &w
		return nil
	}
	w.Direct = nil
	ferr := o.enforce(ctx, w)
	// The route table keeps trying the last Want it was given: that is
	// what the OS holds, or soon will.
	o.want = &w
	if ferr == nil {
		o.warn("route table: removing direct routes failed; nothing goes direct until the next Apply", err)
		return err
	}
	o.warn("route table: removing direct routes failed; destinations the rules no longer send direct still go direct over IPv4, for forwarded IPv6 (Linux; macOS unverified), and for the device's own IPv6 where the leak guard isn't enforced", errors.Join(err, ferr))
	return errors.Join(err, ferr)
}

// grow puts w, the compiled rules, into the OS routing table.
func (o *osRoutes) grow(ctx context.Context, w RouteTableWant, shrinkErr error) error {
	if o.table == nil {
		return nil
	}
	err := o.enforce(ctx, w)
	o.want = &w // the route table keeps trying it
	if err != nil {
		return fmt.Errorf("dataplane: route table: %w", errors.Join(shrinkErr, err))
	}
	return nil
}

func (o *osRoutes) status() RouteTableStatus {
	if o.table == nil {
		return RouteTableStatus{}
	}
	return o.table.Status()
}

// enforce puts w in place with mu let go meanwhile (the engine's serial
// keeps everything else that changes it out).
func (o *osRoutes) enforce(ctx context.Context, w RouteTableWant) error {
	o.mu.Unlock()
	defer o.mu.Lock()
	return o.table.Enforce(ctx, w)
}

// routeTableWant is what the OS routing table should hold for what runs
// now.
func (e *Engine) routeTableWant() RouteTableWant {
	return RouteTableWant{
		TUN:     e.tunName,
		Overlay: e.networks,
		Direct:  e.ruleTable.Direct(),
		Bypass:  e.endpoints,
		IPv6:    e.mtu > 0 && e.ipv6Off == nil,
		Nodes:   e.nodes,
	}
}

// nodesOf are the overlay addresses s gives its peers inside oc's
// networks, but oc's own, sorted: every peer's, skipped ones too (the
// router drops what it can't carry), IPv6 ones whether or not the
// overlay carries IPv6.
func nodesOf(s netmap.Section, oc OverlayConfig) []netip.Addr {
	var out []netip.Addr
	for _, p := range s.Peers {
		for _, a := range p.Addresses {
			if a.IsValid() && a.Zone() == "" && !a.Is4In6() && oc.inOverlay(a) && a != s.Node.IPv4 && a != s.Node.IPv6 {
				out = append(out, a)
			}
		}
	}
	slices.SortFunc(out, func(a, b netip.Addr) int { return a.Compare(b) })
	return slices.Compact(out)
}

// warn logs msg, and err (which may quote the map) at debug level only.
func (e *Engine) warn(msg string, err error) {
	if e.cfg.Log != nil {
		e.cfg.Log.Warn(msg)
	}
	e.debug(msg, "err", err)
}
