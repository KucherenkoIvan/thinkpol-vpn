package routetable

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/lists"
)

// The policy routing layout (Linux). Mark is also what link sockets carry
// (SocketControl), so they skip Table.
const (
	// Mark is the firewall mark on the transports' sockets.
	Mark = 0x7470
	// Table holds the tunnel's routes: the defaults into the TUN, an
	// unreachable default behind each, a throw route per direct prefix and
	// per link endpoint.
	Table = 0x7470
	// PriorityLinks looks up the main table, without its default routes,
	// for lookups bound to a physical interface: the kernel resolving the
	// gateway of a route given with its device (a DHCP client's default
	// route, also one inside the overlay's range or on a subnet not
	// mirrored yet), and sockets bound to it, which routing can't keep in
	// the tunnel anyway (the firewall's job).
	PriorityLinks = 5298
	// PriorityOverlay looks the overlay's networks up in Table, before
	// anything else unbound: no route in main (a DHCP server's classless route
	// into the overlay's range, an on-link subnet overlapping it) gets
	// overlay traffic.
	PriorityOverlay = 5299
	// PriorityMain looks up the main table for the subnets the physical
	// interfaces reach on-link inside the local ranges, and nothing else:
	// no other route there (a DHCP server's classless routes, another
	// VPN's, an "on-link" public subnet a hostile network hands out) beats
	// the tunnel.
	PriorityMain = 5300
	// PriorityTunnel sends every packet without Mark to Table; what Table
	// throws, and marked packets, go on to the main table and its
	// physical default route.
	PriorityTunnel = 5301
	// unreachableMetric puts the unreachable routes behind the TUN's, so
	// traffic is dropped whenever the TUN can't take it (no IPv6; for the
	// overlay, the TUN down or gone too).
	unreachableMetric = 2048
)

// RouteScope is what a device's route table takes into the tunnel: config.json's
// mode tunnel or network.
type RouteScope string

const (
	// RouteScopeAll, the default: everything but what the rules send
	// direct (PolicyRouting, SplitRoutes).
	RouteScopeAll RouteScope = "all"
	// RouteScopeOverlay: the other nodes' overlay addresses alone
	// (Want.Nodes), beside another VPN that keeps everything else.
	RouteScopeOverlay RouteScope = "overlay"
)

// Want is what route-table enforcement puts in place.
type Want struct {
	// RouteScope is what goes into the TUN; anything but
	// RouteScopeOverlay is RouteScopeAll. RouteScopeOverlay lays out TUN,
	// Nodes and IPv6 alone (nodeRouting, nodeRoutes): not the overlay's
	// networks, the direct set, the endpoints or the upstreams.
	RouteScope RouteScope
	// Nodes are the other nodes' overlay addresses, from the map: with
	// RouteScopeOverlay the only destinations routed into the TUN.
	Nodes []netip.Addr
	// TUN is the overlay interface: everything not direct goes there.
	TUN string
	// Overlay are the space's overlay networks, looked up in the main
	// table (the TUN's own routes) ahead of everything else.
	Overlay []netip.Prefix
	// Direct are the destinations that go around the tunnel, through the
	// physical default route (the rules' direct set). Nil is none.
	Direct *lists.Set
	// Bypass are the link endpoints: always around the tunnel, so links
	// never loop into it, whatever marks they carry.
	Bypass []netip.Addr
	// IPv6 says the TUN carries IPv6. Without it IPv6 is unreachable but
	// for direct destinations and endpoints: it never leaks around the
	// tunnel.
	IPv6 bool
	// Upstreams are the resolver's direct DNS upstreams. On macOS their
	// sockets are bound to the physical interface (SocketControl), which
	// reaches only what a route on that interface reaches: each gets a
	// route scoped to the interface (one only such sockets use), unless
	// it is on-link. Linux's sockets carry the mark instead: unused there.
	// The guard exempts them too (GuardFor), for an OS without marks: to
	// their port, so they carry it.
	Upstreams []netip.AddrPort
}

// Equal reports whether w and o put the same routes in place.
func (w Want) Equal(o Want) bool {
	return w.RouteScope == o.RouteScope && slices.Equal(bypass(w.Nodes), bypass(o.Nodes)) &&
		w.TUN == o.TUN && w.IPv6 == o.IPv6 && w.Direct.Equal(o.Direct) &&
		slices.Equal(bypass(w.Bypass), bypass(o.Bypass)) && slices.Equal(prefixes(w.Overlay), prefixes(o.Overlay)) &&
		slices.Equal(upstreams(w.Upstreams), upstreams(o.Upstreams))
}

// upstreams sorts and deduplicates valid upstreams, unmapped and without
// zones (as bypass does their addresses).
func upstreams(aps []netip.AddrPort) []netip.AddrPort {
	out := make([]netip.AddrPort, 0, len(aps))
	for _, ap := range aps {
		if a := ap.Addr(); a.IsValid() && !a.IsUnspecified() {
			out = append(out, netip.AddrPortFrom(a.Unmap().WithZone(""), ap.Port()))
		}
	}
	slices.SortFunc(out, func(a, b netip.AddrPort) int { return a.Compare(b) })
	return slices.Compact(out)
}

// upstreamAddrs are the addresses of upstreams(aps), each once.
func upstreamAddrs(aps []netip.AddrPort) []netip.Addr {
	var out []netip.Addr
	for _, ap := range upstreams(aps) {
		out = append(out, ap.Addr())
	}
	return slices.Compact(out)
}

// bypass sorts and deduplicates valid addresses, unmapped and without
// zones: endpoints, node addresses.
func bypass(addrs []netip.Addr) []netip.Addr {
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		if a.IsValid() && !a.IsUnspecified() {
			out = append(out, a.Unmap().WithZone(""))
		}
	}
	slices.SortFunc(out, func(a, b netip.Addr) int { return a.Compare(b) })
	return slices.Compact(out)
}

// prefixes sorts and deduplicates masked, valid prefixes.
func prefixes(ps []netip.Prefix) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(ps))
	for _, p := range ps {
		if p.IsValid() {
			out = append(out, p.Masked())
		}
	}
	slices.SortFunc(out, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	return slices.Compact(out)
}

// TrustedOnLink is whether one of the physical interfaces' on-link
// subnets keeps its main-table lookup ahead of the tunnel: only one lying
// entirely inside the local ranges (lists.Local: RFC 1918 LANs,
// link-local, ULA) and inside direct, the destinations the rules send
// around the tunnel. Whatever public subnet a network makes "on-link" (a
// DHCP address 1.1.1.50/24, a PPP peer, a router advertisement's prefix:
// TunnelCrack's LocalNet) goes through the tunnel like any other
// destination, and so does a private one the rules tunnel or block: a
// hostile network can't widen what goes direct.
func TrustedOnLink(p netip.Prefix, direct *lists.Set) bool {
	if !p.IsValid() || p.Bits() == 0 {
		return false
	}
	var b lists.Builder
	if b.AddPrefix(p) != nil {
		return false
	}
	set, _ := b.Build()
	return set.Minus(lists.Local()).IsEmpty() && set.Minus(direct).IsEmpty()
}

// TUNUp reports whether s shows w's TUN up, able to hold its routes.
func TUNUp(w Want, s netcfg.Survey) bool {
	for _, l := range s.Links {
		if l.Name == w.TUN {
			return l.Up
		}
	}
	return false
}

func overlaps(p netip.Prefix, among []netip.Prefix) bool {
	for _, q := range among {
		if p.Overlaps(q) {
			return true
		}
	}
	return false
}

// PolicyRouting is w as netcfg configuration for Linux, for each family,
// given the OS's routing (s):
//
//	rule 5298: oif <every link but the TUN and lo> lookup main suppress_prefixlength 0
//	rule 5299: to <overlay network> lookup 0x7470
//	rule 5300: to <trusted on-link subnet> lookup main suppress_prefixlength 0
//	rule 5301: not fwmark 0x7470 lookup 0x7470
//	table 0x7470: <overlay network> dev <TUN>    (IPv6 only while the TUN carries it)
//	              unreachable <overlay network> metric 2048
//	              default dev <TUN>              (IPv6 only while the TUN carries it)
//	              unreachable default metric 2048 (IPv4 only while the TUN is down)
//	              throw <direct prefix>, throw <endpoint>
//
// Direct traffic and endpoints are thrown on to the main table, so they
// follow the physical default route wherever it points: nothing here names
// the gateway. Everything else meets the TUN's default or, when the TUN
// can't take it, the unreachable one: it never falls through to the main
// table.
func PolicyRouting(w Want, s netcfg.Survey) netcfg.Config {
	var cfg netcfg.Config
	overlay := prefixes(w.Overlay)
	var onLink []netip.Prefix
	for _, p := range s.OnLink {
		if TrustedOnLink(p, w.Direct) && !overlaps(p, overlay) {
			onLink = append(onLink, p)
		}
	}
	onLink = prefixes(onLink)
	up := TUNUp(w, s)
	for _, f := range []netcfg.Family{netcfg.IPv4, netcfg.IPv6} {
		for _, l := range s.Links {
			if l.Name != w.TUN && l.Name != "lo" {
				cfg.Rules = append(cfg.Rules, netcfg.Rule{Family: f, Priority: PriorityLinks, Oif: l.Name, SuppressDefaultRoutes: true})
			}
		}
		for _, p := range overlay {
			if netcfg.FamilyOf(p.Addr()) == f {
				cfg.Rules = append(cfg.Rules, netcfg.Rule{Family: f, Priority: PriorityOverlay, Dst: p, Table: Table})
			}
		}
		for _, p := range onLink {
			if netcfg.FamilyOf(p.Addr()) == f {
				// Without its default: a subnet whose own route is gone
				// must not find main's default.
				cfg.Rules = append(cfg.Rules, netcfg.Rule{Family: f, Priority: PriorityMain, Dst: p, SuppressDefaultRoutes: true})
			}
		}
		cfg.Rules = append(cfg.Rules, netcfg.Rule{Family: f, Priority: PriorityTunnel, Table: Table, Mark: Mark, Invert: true})
	}
	for _, p := range overlay {
		if up && (p.Addr().Is4() || w.IPv6) {
			cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: p, Interface: w.TUN, Table: Table})
		}
		cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: p, Type: netcfg.RouteUnreachable, Metric: unreachableMetric, Table: Table})
	}
	thrown := lists.Builder{}
	thrown.AddSet(w.Direct)
	for _, a := range bypass(w.Bypass) {
		_ = thrown.AddPrefix(netip.PrefixFrom(a, a.BitLen())) // an IPv4-mapped endpoint was unmapped
	}
	set, _ := thrown.Build()
	throws := set.Prefixes()
	all4 := netip.PrefixFrom(netip.IPv4Unspecified(), 0)
	// (All of IPv4 direct, which the overlay's network never allows, is a
	// throw default instead.) IPv4's unreachable default is there only
	// while the TUN is down: a reject route answers the kernel's gateway
	// lookups for a new interface before the rules for it exist, which
	// the TUN's own default, bound to the TUN, lets through to main.
	switch {
	case slices.Contains(throws, all4):
	case up:
		cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: all4, Interface: w.TUN, Table: Table})
	default:
		cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: all4, Type: netcfg.RouteUnreachable, Metric: unreachableMetric, Table: Table})
	}
	all6 := netip.PrefixFrom(netip.IPv6Unspecified(), 0)
	if up && w.IPv6 {
		cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: all6, Interface: w.TUN, Table: Table})
	}
	cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: all6, Type: netcfg.RouteUnreachable, Metric: unreachableMetric, Table: Table})
	for _, p := range throws {
		cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: p, Type: netcfg.RouteThrow, Table: Table})
	}
	return cfg
}

// nodeRouting is a RouteScopeOverlay Want as netcfg configuration for
// Linux, for each family:
//
//	rule 5299: lookup 0x7470
//	table 0x7470: <node address>/32 dev <TUN>   (/128: only while the TUN carries IPv6)
//	              unreachable <node address>/32 metric 2048
//	table main:   the same two routes per node address
//
// A lookup that finds no node address in the table goes on to the rules
// after it and main, so everything else follows the OS's routing and
// whatever other software put ahead of it: another VPN's subnet inside
// the space's network too. A node address meets the TUN or, while the TUN
// is down or gone, its unreachable route: never main's other routes.
//
// The copies in main are for another VPN's rules ahead of 5299 that look
// main up first and then their own table with a default in it (NetBird's
// `lookup main suppress_prefixlength 0` and `not fwmark … lookup <its
// table>`, wg-quick's pair): main's host routes answer for the node
// addresses before that default does. A node address main holds a route
// of no owner's for (s.Held) gets no copy: the kernel refuses a second
// route with its destination and metric, and that route answers there
// anyway.
func nodeRouting(w Want, s netcfg.Survey) netcfg.Config {
	var cfg netcfg.Config
	for _, f := range []netcfg.Family{netcfg.IPv4, netcfg.IPv6} {
		cfg.Rules = append(cfg.Rules, netcfg.Rule{Family: f, Priority: PriorityOverlay, Table: Table})
	}
	up := TUNUp(w, s)
	for _, a := range bypass(w.Nodes) {
		p := netip.PrefixFrom(a, a.BitLen())
		tables := []int{Table, 0}
		if slices.Contains(s.Held, p) {
			tables = tables[:1]
		}
		for _, t := range tables {
			if up && (a.Is4() || w.IPv6) {
				cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: p, Interface: w.TUN, Table: t})
			}
			cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: p, Type: netcfg.RouteUnreachable, Metric: unreachableMetric, Table: t})
		}
	}
	return cfg
}

// Enforcer keeps Want in place through a netcfg configurator of
// OwnerRouteTable: it applies each Want it is given, and applies it again
// when Watch reports a change (an interface going down or up, its
// subnets, the physical gateway, someone removing a route or rule of
// ours or adding a rule with our protocol), every Backstop anyway, and
// every RetryAfter while that fails: while the routes fail, events wait
// for that retry, RetryAfter after the last attempt, rather than
// re-applying a debounce later (a failing Apply's undo is itself an
// event). Close removes everything, a crashed run's included. With a
// Guard, the guard follows the routes at each step, never wider than the
// routes in place nor the last Want (guardFor), with a status of its own:
// its failure never undoes the routes or fails an Enforce.
type Enforcer struct {
	cfg   netcfg.Configurator
	guard Guard // nil: routes only
	log   *slog.Logger
	// now: the clock the warn rate limit reads.
	now func() time.Time

	// enforcing serializes Enforce and Close, which pause the watcher (it
	// re-applies on its own goroutine, never at the same time): so the
	// configurator and the guard are used by one goroutine at a time, and
	// the watcher doesn't wade through an Apply's own tens of thousands of
	// events.
	enforcing sync.Mutex
	closed    bool // set under enforcing and mu: Status reads it under mu
	stopWatch context.CancelFunc
	watching  chan struct{} // closed when the watcher has stopped

	// mu guards what Status and the watcher read; never held during an
	// Apply.
	mu   sync.Mutex
	want *Want // last given
	// applied is the last Want whose routes went in: what the last
	// successful Apply put in place, which stays while want's fail (an
	// Apply is all or nothing). The guard is never wider than it nor
	// than want (guardFor). Non-nil only with want.
	applied *Want
	failing bool // the last Apply or re-Apply of want's routes failed
	// lastAttempt is when the last Apply or re-Apply of the routes ended:
	// while failing, the next comes RetryAfter later (retryIn).
	lastAttempt time.Time
	// unsupported: the OS can't enforce the table at all (a kernel without
	// rule protocols); nothing is retried.
	unsupported bool
	// guardFailing: the guard's last Apply failed (retried every
	// RetryAfter); guardUnsupported: the OS can't hold it (terminal).
	guardFailing, guardUnsupported bool

	status Status

	// The warns of the failures retried every RetryAfter, each limited on
	// its own (warnLimit): the guard's apply, the routes' re-apply, and
	// subscribing to the routes' and the guard's changes.
	guardWarn, reapplyWarn, watchWarn, guardWatchWarn warnLimit
	// corruptWarned are the corrupt route records the last survey found,
	// each warned of once.
	corruptWarned map[corruptSeen]bool
}

// Status is what an Enforcer reports: numbers and codes only.
type Status struct {
	// Enforced says the last Want's routes are in place: false before the
	// first Enforce and while putting them back fails.
	Enforced bool
	// Error says what is wrong with the routes: ErrorApply, ErrorReapply,
	// ErrorUnsupported or ErrorTUNDown (then Enforced is false too); empty
	// otherwise.
	Error ErrorCode
	// GuardEnforced says the leak guard is in place for the routes in
	// place and the last Want (guardFor: what both exempt; the last
	// Want's own once its routes are in): false without a Guard, before
	// the first Enforce, and while applying it fails.
	GuardEnforced bool
	// GuardError says what is wrong with the guard: ErrorGuard or
	// ErrorGuardUnsupported; empty otherwise (no Guard included).
	GuardError ErrorCode
	// Routes is how many routes the last applied Want put in Table.
	Routes int
	// LastApply is how long the last successful Apply took.
	LastApply time.Duration
	// Reapplies counts re-Applies after any trigger (most change
	// nothing), the guard's alone included: ReappliesBy.Total().
	Reapplies uint64
	// ReappliesBy splits Reapplies by what triggered each.
	ReappliesBy Triggers
	// Events counts the routing events the configurator's Watch signalled
	// for, by kind (netcfg.EventCounter); zero where it counts none, and
	// after Close.
	Events netcfg.WatchEvents
	// RulesAhead counts what other software has in place that may route
	// around the tunnel and the layout can't override (Layout.Ahead): policy
	// rules before ours (a mesh VPN's, say) on Linux, host routes over
	// tunneled destinations on macOS.
	RulesAhead int
	// OverlayAhead counts foreign host routes inside the overlay's
	// networks that nothing outranks (macOS, Layout.OverlayAhead): a peer's
	// traffic leaves around the tunnel.
	OverlayAhead int
	// CorruptRecords counts the route records netcfg found corrupt in
	// this boot (macOS, netcfg.Survey.CorruptRecords), as of the last
	// survey: the routes they named are left in place as foreign.
	CorruptRecords int
	// UnownedRoutes counts the routes with thinkpol's route flag that no
	// record names (macOS, netcfg.Survey.UnownedRoutes), as of the last
	// survey: with a corrupt record, the routes it named that are still
	// there.
	UnownedRoutes int
}

// Triggers counts re-applies by what triggered them. Their sum (Total)
// is Status.Reapplies.
type Triggers struct {
	// Change: a burst of the routing events Watch reports.
	Change uint64
	// Backstop: Backstop passed without one.
	Backstop uint64
	// Retry: RetryAfter passed while the routes or the guard failed.
	Retry uint64
	// Resume: the check after an Enforce of a new Want, for what changed
	// while the watcher was paused.
	Resume uint64
	// Guard: the guard's own Watch, or its watch subscribed again after
	// a failure; the guard alone is put back.
	Guard uint64
}

// Total is the re-applies of every trigger.
func (c Triggers) Total() uint64 { return c.Change + c.Backstop + c.Retry + c.Resume + c.Guard }

// Trigger is what triggered a re-apply, as the log names it.
type Trigger string

// triggerEnforce is an Enforce's own Apply, which isn't a re-apply.
const triggerEnforce Trigger = ""

// The triggers.
const (
	TriggerChange   Trigger = "change"
	TriggerBackstop Trigger = "backstop"
	TriggerRetry    Trigger = "retry"
	TriggerResume   Trigger = "resume"
	TriggerGuard    Trigger = "guard"
)

// count adds one re-apply triggered by t.
func (c *Triggers) count(t Trigger) {
	switch t {
	case TriggerChange:
		c.Change++
	case TriggerBackstop:
		c.Backstop++
	case TriggerRetry:
		c.Retry++
	case TriggerResume:
		c.Resume++
	case TriggerGuard:
		c.Guard++
	default:
		panic(fmt.Sprintf("routetable: a re-apply counted under trigger %q", t))
	}
}

// ErrorCode is what Status.Error and Status.GuardError say is wrong: a
// code; the log has the detail.
type ErrorCode string

// The error codes.
const (
	ErrorApply   ErrorCode = "apply_failed"   // applying the route table failed
	ErrorReapply ErrorCode = "reapply_failed" // putting the route table back failed
	// ErrorUnsupported: the kernel can't hold the table (rules need
	// Linux 4.17 or later); terminal.
	ErrorUnsupported ErrorCode = "unsupported"
	// ErrorTUNDown: the TUN is down or gone; everything but direct
	// destinations is unreachable until it is back.
	ErrorTUNDown ErrorCode = "tun_down"
	// ErrorGuard: the routes may be in place, the leak guard isn't (or
	// isn't up to date); retried every RetryAfter.
	ErrorGuard ErrorCode = "guard_failed"
	// ErrorGuardUnsupported: the OS can't hold the leak guard (Linux: no
	// nf_tables; macOS: pf's main ruleset has no `anchor "com.apple/*"`);
	// terminal. Interface-bound sockets aren't confined.
	ErrorGuardUnsupported ErrorCode = "guard_unsupported"
)

const (
	// debounce coalesces a burst of routing events into one re-Apply.
	debounce = 200 * time.Millisecond
	// Backstop re-applies even without an event: one dump of the table,
	// changing nothing when nothing changed.
	Backstop = time.Minute
	// RetryAfter re-applies while the last attempt failed (a TUN that is
	// down can't take its route back).
	RetryAfter = 5 * time.Second
)

// Open starts enforcing routes only through c, which it owns from now on
// (Close closes it). Nothing is in place until the first Enforce.
func Open(c netcfg.Configurator, log *slog.Logger) *Enforcer {
	return OpenWithGuard(c, nil, log)
}

// OpenWithGuard is Open with g enforced along with the routes (nil:
// none); it owns g too.
func OpenWithGuard(c netcfg.Configurator, g Guard, log *slog.Logger) *Enforcer {
	return openWithClock(c, g, log, time.Now)
}

// openWithClock is OpenWithGuard with now as the clock the warn rate
// limit reads.
func openWithClock(c netcfg.Configurator, g Guard, log *slog.Logger, now func() time.Time) *Enforcer {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	e := &Enforcer{cfg: c, guard: g, log: log, now: now}
	e.startWatching(false)
	return e
}

// New opens an Enforcer on this host's routing (the calling thread's
// network namespace), with g (nil: none). errors.ErrUnsupported where
// netcfg has no adapter.
func New(g Guard, log *slog.Logger) (*Enforcer, error) {
	c, err := netcfg.New(netcfg.OwnerRouteTable)
	if err != nil {
		return nil, err
	}
	return OpenWithGuard(c, g, log), nil
}

// Clear removes what an Enforcer of this host left (a crash), with
// nothing put in place: for a device that starts without connecting. g
// (nil: none) is a fresh Guard of the host, whose Close removes the
// crashed run's guard, only while this process holds the route table's
// owner lock: whatever keeps netcfg from taking it (another live run,
// or any failure on the way) may mean the guard there is live, so it is
// left alone and the error returned. A Close of the routes that fails
// still lets go of the lock (netcfg.Configurator).
func Clear(g Guard) error {
	return clearWith(func() (netcfg.Configurator, error) { return netcfg.New(netcfg.OwnerRouteTable) }, g)
}

// clearWith is Clear with the owner's configurator from open.
func clearWith(open func() (netcfg.Configurator, error), g Guard) error {
	var held func() error
	if g != nil {
		held = g.Close
	}
	return netcfg.ClearWith(open, held)
}

// startWatching starts the watcher; with check it re-applies first, for
// what changed while it wasn't watching.
func (e *Enforcer) startWatching(check bool) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	e.stopWatch, e.watching = cancel, done
	go func() {
		defer close(done)
		defer cancel() // a watcher that stops on its own lets go of its subscriptions
		e.watch(ctx, check)
	}()
}

// pauseWatching stops the watcher, letting a re-Apply it started finish.
func (e *Enforcer) pauseWatching() {
	e.stopWatch()
	<-e.watching
}

// Enforce puts w's routes in place, all or nothing: on failure what was
// in place stays, Enforce fails, and the watcher tries w again every
// RetryAfter. The guard, if any, follows routes that went in: none
// before the first (a crashed run's stays until Close removes it); its
// own failure doesn't fail Enforce (Status.GuardError says it, and the
// watcher retries it).
func (e *Enforcer) Enforce(ctx context.Context, w Want) error {
	if w.TUN == "" {
		return errors.New("routetable: no TUN")
	}
	e.enforcing.Lock()
	defer e.enforcing.Unlock()
	if e.closed {
		return netcfg.ErrClosed
	}
	e.mu.Lock()
	same := e.want != nil && e.want.Equal(w) && !e.failing && !e.guardFailing
	unsupported := e.unsupported
	e.mu.Unlock()
	if unsupported {
		return fmt.Errorf("routetable: the route table needs Linux 4.17 or later: %w", errors.ErrUnsupported)
	}
	if same {
		return nil
	}
	e.pauseWatching()
	defer e.startWatching(true)
	return e.apply(ctx, w, triggerEnforce)
}

// apply puts w in place against the OS's routing as it is now, records
// it as the last Want (and the last applied one if its routes went in),
// then puts the guard for that state in place (guardFor). The watcher is
// paused or apply runs on it. A re-apply names its trigger; an Enforce's
// own Apply has none. Only the routes' failure is returned.
func (e *Enforcer) apply(ctx context.Context, w Want, trigger Trigger) error {
	again := trigger != triggerEnforce
	start := time.Now()
	s, err := e.cfg.Survey(ctx)
	var l Layout
	if err == nil {
		e.noteCorrupt(s)
		l = LayoutOf(w, s)
		err = e.cfg.Apply(ctx, l.Config)
	}
	took := time.Since(start)
	e.mu.Lock()
	e.want = &w
	e.failing, e.lastAttempt = err != nil, time.Now()
	if err == nil {
		e.applied = &w
	}
	held := e.applied
	e.mu.Unlock()
	// None before the first routes go in: a first Apply that fails fails
	// the agent's start, whose Close removes any guard, a crashed run's
	// too (TP-157). One here would only reset IPv6 flows on each retry.
	if held != nil {
		e.applyGuard(ctx, guardFor(*held, w))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status.Enforced = err == nil
	if again {
		e.status.ReappliesBy.count(trigger)
	}
	if err != nil {
		e.status.Error = ErrorApply
		if again {
			e.status.Error = ErrorReapply
		}
		if errors.Is(err, errors.ErrUnsupported) {
			e.unsupported, e.status.Error = true, ErrorUnsupported
		}
		return fmt.Errorf("routetable: %w", err)
	}
	e.status.Error = ""
	// Whoever applied them, the routes are in: a re-apply failing next is
	// a failure of its own.
	e.logCleared(&e.reapplyWarn, "route table: the routes are in place again")
	if !TUNUp(w, s) {
		e.status.Enforced, e.status.Error = false, ErrorTUNDown
	}
	e.status.RulesAhead, e.status.OverlayAhead = l.Ahead, l.OverlayAhead
	if !again || e.status.Routes != len(l.Config.Routes) {
		args := []any{"routes", len(l.Config.Routes), "took", took.Round(time.Millisecond)}
		if again {
			args = append(args, "trigger", trigger)
		}
		e.log.Info("route table applied", args...)
		e.status.LastApply = took
	}
	e.status.Routes = len(l.Config.Routes)
	return nil
}

// guardFor is the one rule for the guard: for the routes in place
// (held, the last applied Want) and the rules (want, the last given), it
// is held's, its Direct and Upstreams cut to what want's guard exempts
// too; TUN and Mark are held's. Never wider than either; once want's
// routes are in, held == want and it is GuardFor(want). While they fail,
// a failed shrink narrows it, a failed grow keeps held's, and a change
// that adds some prefixes and drops others exempts only those it keeps.
// What held routes direct and the guard no longer exempts is refused,
// never leaked: the device's IPv6 that goes direct by routing still
// leaves through a physical interface, where the guard refuses it.
func guardFor(held, want Want) Exempt {
	g, w := GuardFor(held), GuardFor(want)
	g.Direct = g.Direct.Intersect(w.Direct)
	g.Upstreams = intersectUpstreams(g.Upstreams, w.Upstreams)
	return g
}

// intersectUpstreams are the upstreams in both a and b. b is
// binary-searched, so it must be as upstreams leaves it (sorted,
// compacted), and a too, or its duplicates would repeat: both are put
// through upstreams here rather than trusted to be.
func intersectUpstreams(a, b []netip.AddrPort) []netip.AddrPort {
	b = upstreams(b)
	var out []netip.AddrPort
	for _, ap := range upstreams(a) {
		if _, ok := slices.BinarySearchFunc(b, ap, netip.AddrPort.Compare); ok {
			out = append(out, ap)
		}
	}
	return out
}

// corruptSeen is a corrupt route record as a survey found it: one that
// comes back, or comes back changed, is another.
type corruptSeen struct {
	path, reason string
	modified     int64
}

// noteCorrupt counts the corrupt route records and the unowned routes a
// survey found, and warns of each record by its path, with why it is
// corrupt: once while surveys keep finding it unchanged, again once it
// goes and comes back or comes back with a new reason or mtime (an
// overlay's record corrupted, rewritten and corrupted again).
func (e *Enforcer) noteCorrupt(s netcfg.Survey) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status.CorruptRecords, e.status.UnownedRoutes = len(s.CorruptRecords), s.UnownedRoutes
	seen := make(map[corruptSeen]bool, len(s.CorruptRecords))
	for _, r := range s.CorruptRecords {
		k := corruptSeen{r.Path, r.Reason, r.Modified.UnixNano()}
		seen[k] = true
		if !e.corruptWarned[k] {
			e.log.Warn("route table: a corrupt route record holds no routes; the routes it named count as foreign here (an owner already running when its record went bad still removes its own; the rest stay until reboot, unless they went with their owner's interface)", "record", r.Path, "reason", r.Reason)
		}
	}
	e.corruptWarned = seen
}

// applyGuard puts guard x in place and says how that went in the
// status; nothing once the OS turned out unable to hold it.
func (e *Enforcer) applyGuard(ctx context.Context, x Exempt) {
	if e.guard == nil {
		return
	}
	e.mu.Lock()
	unsupported := e.guardUnsupported
	e.mu.Unlock()
	if unsupported {
		return
	}
	err := e.guard.Apply(ctx, x)
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case err == nil:
		e.guardFailing, e.status.GuardEnforced, e.status.GuardError = false, true, ""
		e.logCleared(&e.guardWarn, "route table: the leak guard is in place again")
	case errors.Is(err, ErrGuardUnsupported):
		e.guardFailing, e.guardUnsupported = false, true
		e.status.GuardEnforced, e.status.GuardError = false, ErrorGuardUnsupported
		// Terminal: nothing retries the guard.
		e.warnTerminal(&e.guardWarn, "route table: the OS can't hold the leak guard; sockets bound to an interface aren't confined", err)
	default:
		if ctx.Err() == nil {
			// One cut short by its context says nothing of the guard.
			e.warnRetry(&e.guardWarn, "route table: applying the leak guard failed, retrying", err)
		}
		e.guardFailing = true
		e.status.GuardEnforced, e.status.GuardError = false, ErrorGuard
	}
}

// Status reports the enforcer's state; it never waits for an Apply.
func (e *Enforcer) Status() Status {
	e.mu.Lock()
	st, closed := e.status, e.closed
	e.mu.Unlock()
	st.Reapplies = st.ReappliesBy.Total()
	if c, ok := e.cfg.(netcfg.EventCounter); ok && !closed {
		st.Events = c.WatchEvents()
	}
	return st
}

// Close stops watching and removes everything in place: the guard first,
// then the routes and rules, whose configurator lets go of the owner lock
// last, even when it fails (what it leaves is the owner's next
// configurator's). A second Close returns nil and touches nothing: the
// guard is removed only while the owner lock is held, and after the
// first Close the next run's live guard may be in its place.
func (e *Enforcer) Close() error {
	e.enforcing.Lock()
	defer e.enforcing.Unlock()
	if e.closed {
		return nil
	}
	e.pauseWatching()
	e.mu.Lock()
	e.closed = true
	e.want, e.applied, e.status = nil, nil, Status{}
	e.mu.Unlock()
	var err error
	if e.guard != nil {
		err = e.guard.Close()
	}
	return errors.Join(err, e.cfg.Close())
}

// watch re-applies the last Want after each burst of changes Watch
// reports, every Backstop, and every RetryAfter while that fails; and the
// guard alone after each burst of the guard's own Watch. While the routes
// fail, a burst (and the check) is held until RetryAfter has passed since
// the last attempt: a failing Apply's undo removes rules of ours, an
// event, which would otherwise retry it every debounce.
func (e *Enforcer) watch(ctx context.Context, check bool) {
	var w watches
	e.subscribe(ctx, &w)
	e.subscribeGuard(ctx, &w)
	if check {
		// Subscribed first, so nothing falls between the check and the
		// events.
		if !e.settle(ctx, w.ch) {
			return
		}
		if e.retryIn() == 0 {
			e.reapply(ctx, TriggerResume)
		}
	}
	for {
		wait, retrying, unsupported := e.backstop()
		if unsupported {
			return // nothing to retry: Close still removes what's left
		}
		timer := time.NewTimer(wait)
		trigger := TriggerChange
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-w.rewatch:
			timer.Stop()
			e.subscribe(ctx, &w)
			continue
		case <-w.regwatch:
			timer.Stop()
			e.subscribeGuard(ctx, &w)
			e.reapplyGuard(ctx) // whatever happened meanwhile
			continue
		case _, ok := <-w.gch:
			timer.Stop()
			if !ok {
				// Events may have been lost: subscribe again, then check.
				e.subscribeGuard(ctx, &w)
			} else if !e.settle(ctx, w.gch) {
				return
			}
			e.reapplyGuard(ctx)
			continue
		case <-timer.C:
			trigger = TriggerBackstop
			if retrying {
				trigger = TriggerRetry
			}
		case _, ok := <-w.ch:
			timer.Stop()
			if !ok {
				w.ch, w.rewatch = nil, time.After(RetryAfter)
				continue
			}
			if !e.settle(ctx, w.ch) {
				return
			}
			if e.retryIn() > 0 {
				continue // the timer retries, RetryAfter after the last attempt
			}
		}
		e.reapply(ctx, trigger)
	}
}

// watches are watch's subscriptions: the routes' changes (ch) and the
// guard's (gch), each subscribed again once rewatch or regwatch fires
// after a failure. A nil one is the backstop alone.
type watches struct {
	ch, gch           <-chan struct{}
	rewatch, regwatch <-chan time.Time
}

// subscribe watches the routes' changes, or retries in RetryAfter.
func (e *Enforcer) subscribe(ctx context.Context, w *watches) {
	var err error
	w.ch, err = e.cfg.Watch(ctx)
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		w.ch, w.rewatch = nil, nil // the backstop alone
	case err != nil:
		if ctx.Err() == nil { // a watcher stopping says nothing of the subscription
			e.warnRetry(&e.watchWarn, "route table: watching routes failed, retrying", err)
		}
		w.ch, w.rewatch = nil, time.After(RetryAfter)
	case ctx.Err() == nil: // a watcher stopping recovers nothing
		e.logCleared(&e.watchWarn, "route table: watching routes again")
	}
}

// subscribeGuard watches the guard's changes, if there is a guard the OS
// supports, or retries in RetryAfter.
func (e *Enforcer) subscribeGuard(ctx context.Context, w *watches) {
	e.mu.Lock()
	unsupported := e.guardUnsupported
	e.mu.Unlock()
	if e.guard == nil || unsupported {
		w.gch, w.regwatch = nil, nil
		return
	}
	var err error
	w.gch, err = e.guard.Watch(ctx)
	switch {
	case errors.Is(err, errors.ErrUnsupported), errors.Is(err, ErrGuardUnsupported):
		w.gch, w.regwatch = nil, nil // the backstop alone
	case err != nil:
		if ctx.Err() == nil { // a watcher stopping says nothing of the subscription
			e.warnRetry(&e.guardWatchWarn, "route table: watching the leak guard failed, retrying", err)
		}
		w.gch, w.regwatch = nil, time.After(RetryAfter)
	case ctx.Err() == nil: // a watcher stopping recovers nothing
		e.logCleared(&e.guardWatchWarn, "route table: watching the leak guard again")
	}
}

// backstop is how long watch waits for a change before it re-applies
// anyway: while the routes fail, until RetryAfter after the last attempt
// (retryIn); RetryAfter while the guard alone fails; else Backstop.
// retrying says it is one of the first two; unsupported once the table
// can't be held at all.
func (e *Enforcer) backstop() (wait time.Duration, retrying, unsupported bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.failing:
		wait, retrying = e.retryInLocked(), true
	case e.guardFailing:
		wait, retrying = RetryAfter, true
	default:
		wait = Backstop
	}
	return wait, retrying, e.unsupported
}

// retryIn is how long until the routes may be re-applied: while they
// fail, what is left of RetryAfter since the last attempt; else 0.
func (e *Enforcer) retryIn() time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.retryInLocked()
}

func (e *Enforcer) retryInLocked() time.Duration {
	if !e.failing {
		return 0
	}
	return max(0, RetryAfter-time.Since(e.lastAttempt))
}

// settle waits out debounce from the first event of a burst (a fixed
// window: further events don't restart it, so a steady stream can't starve
// the retry); false if ctx ended.
func (e *Enforcer) settle(ctx context.Context, ch <-chan struct{}) bool {
	timer := time.NewTimer(debounce)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case _, ok := <-ch:
			if !ok {
				return true // the watch loop sees it closed and subscribes again
			}
		case <-timer.C:
			return true
		}
	}
}

// reapply puts the last Want back, counted under trigger.
func (e *Enforcer) reapply(ctx context.Context, trigger Trigger) {
	e.mu.Lock()
	w, unsupported := e.want, e.unsupported
	e.mu.Unlock()
	if w == nil || unsupported || ctx.Err() != nil {
		return
	}
	switch err := e.apply(ctx, *w, trigger); {
	case err == nil:
	case errors.Is(err, errors.ErrUnsupported):
		// Terminal: watch stops.
		e.warnTerminal(&e.reapplyWarn, "route table: the OS can't hold the route table, not retrying", err)
	case ctx.Err() == nil:
		e.warnRetry(&e.reapplyWarn, "route table: putting it back failed, retrying", err)
	}
}

// reapplyGuard puts the guard back alone, by the same rule as apply
// (guardFor), for the routes in place (the last applied Want's) and the
// last Want, whether or not the routes' latest Apply failed: a failed
// Apply leaves the previous routes in place, and they need their guard,
// cut to what the last Want's guard exempts too.
func (e *Enforcer) reapplyGuard(ctx context.Context) {
	e.mu.Lock()
	held, want := e.applied, e.want
	e.mu.Unlock()
	if held == nil || want == nil || ctx.Err() != nil {
		return // no routes in place yet: nothing to guard
	}
	e.applyGuard(ctx, guardFor(*held, *want))
	e.mu.Lock()
	e.status.ReappliesBy.count(TriggerGuard)
	e.mu.Unlock()
}
