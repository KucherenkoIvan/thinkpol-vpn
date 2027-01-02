package dataplane

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// RouteTable enforces the rules in the OS routing table: everything but the
// direct destinations and the links' endpoints into the TUN. Enforce is all or
// nothing, and keeps trying the last w it was given while that fails; Close
// removes everything.
type RouteTable interface {
	Enforce(ctx context.Context, w RouteTableWant) error
	Status() RouteTableStatus
	Close() error
}

type RouteTableWant struct {
	TUN string
	// Overlay is routed into the TUN ahead of everything else.
	Overlay []netip.Prefix
	// Direct goes around the tunnel, through the physical default route. Nil is
	// none.
	Direct *lists.Set
	// LocalNetwork is whether rules.Local has any.
	LocalNetwork bool
	// Broadcasts go into the TUN, whatever else the rules say of them.
	Broadcasts bool
	// Bypass are the link endpoints: always around the tunnel, so links never
	// loop into it.
	Bypass []netip.Addr
	// IPv6 says the TUN carries IPv6. Without it IPv6 is unreachable but
	// for direct destinations and endpoints.
	IPv6 bool
	// Nodes are the other nodes' overlay addresses: what a device that routes
	// the overlay alone takes into the TUN.
	Nodes []netip.Addr
	// ListArrived: only the content of a list the rules use has changed since the last one.
	ListArrived bool
	// Interim: Direct has shrunk, and the rest of the change follows at once.
	Interim bool
	// Apps are rules.Local's.
	Apps []string
	// Sites is where a connection to a site at an address goes: for a [SiteTUN] alone.
	Sites func(name string, at netip.Addr) netmap.Action
}

// SiteTUN is a TUN that keeps the sites of [RouteTableWant.Sites] apart: it takes their packets
// out itself, those that go direct for good.
type SiteTUN interface {
	// Carry gives it what takes a site's packet, with the real address in it by then, to
	// the exit of a chain. That is safe for concurrent use and keeps nothing of the packet.
	Carry(by func(packet []byte, chain string))
}

// RouteTableStatus holds numbers and codes only.
type RouteTableStatus struct {
	// Enforced says the OS routing table holds the rules now; Error says why
	// putting them in place fails.
	Enforced bool
	Error    RouteTableError
	// GuardEnforced says the leak guard is in place: it confines interface-bound
	// sockets, which routing can't.
	GuardEnforced bool
	GuardError    RouteTableError
	// Routes is how many the tunnel's table holds, LastApply how long putting
	// the last change in place took.
	Routes      int
	LastApply   time.Duration
	Reapplies   uint64
	ReappliesBy RouteTableTriggers
	Events      RouteTableEvents
	// RulesAhead counts other software's policy rules ahead of the
	// tunnel's (a mesh VPN's): they may route traffic around it.
	RulesAhead int
	// OverlayAhead counts foreign host routes over overlay addresses the
	// table can't outrank (macOS): those peers' traffic leaves in the
	// clear.
	OverlayAhead int
	// CorruptRecords counts the route records found corrupt in this boot (macOS;
	// the log says why): the routes they named count as foreign.
	CorruptRecords int
	// UnownedRoutes counts the routes with thinkpol's route flag that no
	// record names (macOS): with a corrupt record, its leftovers.
	UnownedRoutes int
	// Sites is what keeps direct sites from working.
	Sites SitesProblem
}

// SitesProblem is a code.
type SitesProblem string

const (
	// SitesRefused: the kernel doesn't take their addresses, so they don't open.
	SitesRefused SitesProblem = "refused"
	// SitesUnanswered: Linux's strict rp_filter drops what answers.
	SitesUnanswered SitesProblem = "unanswered"
	// SitesTaken: another program has addresses of their range (Windows).
	SitesTaken SitesProblem = "taken"
)

// RouteTableTriggers counts re-applies: Change, a burst of routing events;
// Backstop, a minute without one; Retry, while putting it back or the leak
// guard failed; Resume, the check after each new enforcement; Guard, the leak
// guard's own event or a renewed watch (only the guard is put back).
type RouteTableTriggers struct {
	Change, Backstop, Retry, Resume, Guard uint64
}

// RouteTableEvents counts routing events before a burst is coalesced.
// OwnRoutes are changes to thinkpol's routes, by its own write or other
// software's. Addresses is macOS only, Rules Linux only. Lost are events
// assumed to matter unseen: the kernel dropped them or (macOS) a read couldn't
// be parsed.
type RouteTableEvents struct {
	Links, Addresses, Routes, OwnRoutes, Rules, Lost uint64
}

// RouteTableError is a code; the log has the detail.
type RouteTableError string

const (
	RouteTableApplyFailed   RouteTableError = "apply_failed"
	RouteTableReapplyFailed RouteTableError = "reapply_failed"
	RouteTableUnsupported   RouteTableError = "unsupported" // Linux before 4.17; final
	RouteTableTUNDown       RouteTableError = "tun_down"    // traffic is blocked
	RouteTableGuardFailed   RouteTableError = "guard_failed"
	// Final: interface-bound sockets aren't confined.
	RouteTableGuardUnsupported RouteTableError = "guard_unsupported"
)

// bypassOf ignores the port and the protocol: a route has neither.
func bypassOf(endpoints []DialedEndpoint) []netip.Addr {
	var out []netip.Addr
	for _, e := range endpoints {
		out = append(out, e.Address.Addr())
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return slices.Compact(out)
}

// osRoutes keeps one order: the direct routes shrink before the router's table
// changes and grow after, so a destination the rules stop sending direct never
// leaves in the clear meanwhile. A nil table leaves the OS routing alone.
type osRoutes struct {
	table RouteTable
	want  *RouteTableWant
	// mu is the engine's, let go while the table changes.
	mu   *sync.Mutex
	warn func(msg string, err error)
}

// want is read again once change is done.
func (o *osRoutes) around(ctx context.Context, change func() (Step, error), want func() RouteTableWant, trace *applyTrace) (Step, error) {
	shrinkErr := o.shrink(ctx, want())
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

// shrink falls back to nothing direct when removing routes fails (the router
// drops what it calls direct): fail closed. What is still wrong is returned,
// for grow.
func (o *osRoutes) shrink(ctx context.Context, next RouteTableWant) error {
	if o.table == nil || o.want == nil {
		return nil
	}
	old := o.want.Direct
	if old.Minus(next.Direct).IsEmpty() && o.want.Sites == nil {
		return nil
	}
	w := *o.want
	w.Direct, w.Sites, w.Interim = old.Intersect(next.Direct), next.Sites, true
	w.LocalNetwork = w.LocalNetwork && next.LocalNetwork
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

// enforce lets mu go meanwhile; the engine's serial keeps everything else that
// changes o.want out.
func (o *osRoutes) enforce(ctx context.Context, w RouteTableWant) error {
	o.mu.Unlock()
	defer o.mu.Lock()
	return o.table.Enforce(ctx, w)
}

func (e *Engine) routeTableWant() RouteTableWant {
	w := RouteTableWant{
		TUN:     e.tunName,
		Overlay: e.networks,
		Direct:  e.ruleTable.Direct(),
		Bypass:  e.endpoints,
		IPv6:    e.mtu > 0 && e.ipv6Off == nil,
		Nodes:   e.nodes,
		Apps:    e.ownRules.Apps,

		LocalNetwork: len(e.ownRules.LocalNetwork) > 0,
		Broadcasts:   len(e.hearers) > 0,
	}
	if table, names := e.ruleTable, e.nameRules; e.sites != nil {
		w.Sites = func(name string, at netip.Addr) netmap.Action { return table.Way(names, name, at) }
	}
	return w
}

// nodesOf includes skipped peers' addresses (the router drops what it can't
// carry), and IPv6 ones whether or not the overlay carries IPv6.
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

// err may quote the map, so it goes to debug level only.
func (e *Engine) warn(msg string, err error) {
	if e.cfg.Log != nil {
		e.cfg.Log.Warn(msg)
	}
	e.debug(msg, "err", err)
}
