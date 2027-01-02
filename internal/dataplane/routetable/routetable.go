package routetable

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// The policy routing layout (Linux).
const (
	// Mark is on the transports' sockets, so they skip Table.
	Mark  = 0x7470
	Table = 0x7470
	// PriorityUsers looks up the main table for Want.Users' own packets.
	PriorityUsers = 5297
	// PriorityLinks looks up the main table, without its default routes, for
	// lookups bound to a physical interface: the kernel resolving the gateway
	// of a route given with its device (a DHCP client's default route), and
	// sockets bound to it, which routing can't keep in the tunnel anyway (the
	// firewall's job).
	PriorityLinks = 5298
	// PriorityOverlay comes before anything else unbound, so no route in main
	// (a DHCP server's classless route, an overlapping on-link subnet) gets
	// overlay traffic.
	PriorityOverlay = 5299
	// PriorityMain looks up the main table for trusted on-link subnets only
	// (TrustedOnLink), so no other route there beats the tunnel.
	PriorityMain = 5300
	// PriorityTunnel sends every packet without Mark to Table; what Table
	// throws, and marked packets, go on to the main table.
	PriorityTunnel = 5301
	// unreachableMetric puts the unreachable routes behind the TUN's, so
	// traffic is dropped whenever the TUN can't take it.
	unreachableMetric = 2048
)

// Mode is the mode a Want is for.
type Mode string

const (
	// ModeTunnel: everything but what the rules send direct.
	ModeTunnel Mode = "tunnel"
	// ModeLAN: the other nodes' overlay addresses alone, beside
	// another VPN that keeps everything else.
	ModeLAN Mode = "lan"
)

type Want struct {
	// Mode is ModeTunnel unless ModeLAN, which uses TUN,
	// Nodes, IPv6, Bypass and Learned alone.
	Mode Mode
	// Nodes are the other nodes' overlay addresses, used with
	// ModeLAN only.
	Nodes []netip.Addr
	TUN   string
	// SitesTUN is the direct sites' own (macOS, Windows), empty for none.
	SitesTUN string
	// Tunnelled is what of Overlay the TUN gets by a route of the route table's: with a SitesTUN
	// the site addresses that aren't that one's.
	Tunnelled []netip.Prefix
	// Overlay are the space's overlay networks.
	Overlay []netip.Prefix
	// Direct are the destinations that go around the tunnel. Nil is none.
	Direct *lists.Set
	// LocalNetwork: the member has the local network go direct, so Windows' multicast does
	// too, as it does with ModeLAN. Direct may have it without.
	LocalNetwork bool
	// Broadcasts: what goes to everybody on the network or to a group is the TUN's all the
	// same, with ModeLAN too, as the node carries it.
	Broadcasts bool
	// Bypass are the link endpoints: always around the tunnel, so links never
	// loop into it, whatever marks they carry. With ModeLAN they get
	// scoped routes on macOS, and nothing elsewhere.
	Bypass []netip.Addr
	// IPv6 says the TUN carries IPv6. Without it IPv6 is unreachable but for
	// direct destinations and endpoints: it never leaks around the tunnel.
	IPv6 bool
	// Upstreams are the resolver's direct DNS upstreams. On macOS their
	// sockets are bound to the physical interface, so each needs a route
	// scoped to it unless it is on-link; Linux's sockets carry the mark
	// instead. The guard exempts DNS to them, hence the ports.
	Upstreams []netip.AddrPort
	// Learned are the p2p links' addresses. Like Upstreams they get scoped
	// routes on macOS, with ModeLAN too, and nothing elsewhere; the guard,
	// which is about IPv6, doesn't know them.
	Learned []netip.Addr
	// Users are whose own packets go around the tunnel, whatever their
	// destination: the transports' programs. Linux alone has them.
	Users []uint32
	// ListArrived: Direct differs from the last by the content of a list alone. Android,
	// whose routes change only with a new TUN, leaves some of it for the next start.
	ListArrived bool
	// Interim: Direct has shrunk, and the rest of the change follows at once, which Android
	// waits for with a new TUN.
	Interim bool
	// Apps are the only ones whose packets go into the tunnel; none is every app.
	// Android alone has them.
	Apps []string
	// Sites is where a connection to a site at an address goes, by the rules for names and
	// addresses together. Android alone asks it, and has none in ModeLAN.
	Sites func(name string, at netip.Addr) netmap.Action
}

func (w Want) Equal(o Want) bool {
	return w.Mode == o.Mode && slices.Equal(bypass(w.Nodes), bypass(o.Nodes)) &&
		w.TUN == o.TUN && w.SitesTUN == o.SitesTUN && w.IPv6 == o.IPv6 && w.LocalNetwork == o.LocalNetwork && w.Broadcasts == o.Broadcasts && w.Direct.Equal(o.Direct) &&
		slices.Equal(bypass(w.Bypass), bypass(o.Bypass)) && slices.Equal(prefixes(w.Overlay), prefixes(o.Overlay)) && slices.Equal(w.Tunnelled, o.Tunnelled) &&
		slices.Equal(upstreams(w.Upstreams), upstreams(o.Upstreams)) && slices.Equal(w.Users, o.Users) &&
		slices.Equal(bypass(w.Learned), bypass(o.Learned)) && slices.Equal(w.Apps, o.Apps)
}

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

func upstreamAddrs(aps []netip.AddrPort) []netip.Addr {
	var out []netip.Addr
	for _, ap := range upstreams(aps) {
		out = append(out, ap.Addr())
	}
	return slices.Compact(out)
}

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

// TrustedOnLink is whether an on-link subnet keeps its main-table lookup ahead
// of the tunnel: only one entirely inside the local ranges and inside direct.
// Any other goes through the tunnel, so a hostile network can't widen what
// goes direct by making a public subnet "on-link" (TunnelCrack's LocalNet).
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

// PolicyRouting is w as netcfg configuration for Linux, for each family:
//
//	rule 5297: uidrange <each of Users> lookup main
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
// What is thrown follows the physical default route wherever it points:
// nothing here names the gateway. Everything else never falls through to the
// main table.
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
		for _, u := range w.Users {
			cfg.Rules = append(cfg.Rules, netcfg.Rule{Family: f, Priority: PriorityUsers, UID: u})
		}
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
				// Without its default: a subnet whose own route is gone must
				// not find main's default.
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
	if w.Broadcasts {
		cfg.Routes = append(cfg.Routes, broadcastRoutes(w, up, Table)...)
		set = set.Minus(broadcasts)
	}
	throws := set.Prefixes()
	all4 := netip.PrefixFrom(netip.IPv4Unspecified(), 0)
	// All of IPv4 direct is a throw default instead. IPv4's unreachable
	// default is there only while the TUN is down: a reject route answers the
	// kernel's gateway lookups for a new interface before the rules for it
	// exist, which the TUN's own default, bound to the TUN, lets through to
	// main.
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

var (
	everybody  = netip.MustParsePrefix("255.255.255.255/32")
	groups4    = netip.MustParsePrefix("224.0.0.0/4")
	groups6    = netip.MustParsePrefix("ff00::/8")
	broadcasts = setOf(everybody, groups4, groups6)
)

func setOf(ps ...netip.Prefix) *lists.Set {
	var b lists.Builder
	for _, p := range ps {
		_ = b.AddPrefix(p)
	}
	s, _ := b.Build()
	return s
}

// groupMetric puts the TUN's route for IPv6's groups ahead of the kernel's, which come before
// every rule (netcfg.TableLocal).
const groupMetric = 128

// broadcastRoutes are Linux's for Want.Broadcasts, the IPv4 ones in table.
func broadcastRoutes(w Want, up bool, table int) (out []netcfg.Route) {
	if !up {
		return nil
	}
	for _, p := range []netip.Prefix{everybody, groups4} {
		out = append(out, netcfg.Route{Dst: p, Interface: w.TUN, Table: table})
	}
	if w.IPv6 {
		out = append(out, netcfg.Route{Dst: groups6, Interface: w.TUN, Table: netcfg.TableLocal, Metric: groupMetric})
	}
	return out
}

// nodeRouting is a ModeLAN Want as netcfg configuration for Linux,
// for each family:
//
//	rule 5299: lookup 0x7470
//	table 0x7470: <node address>/32 dev <TUN>   (/128: only while the TUN carries IPv6)
//	              unreachable <node address>/32 metric 2048
//	table main:   the same two routes per node address
//
// The copies in main are for another VPN's rules ahead of 5299 that look main
// up first and then their own table with a default in it (as
// wg-quick's do): main's host routes answer before that default does. A node
// address someone else's route in main holds (s.Held) gets no copy: the kernel
// refuses a second route with its destination and metric, and that route
// answers there anyway.
func nodeRouting(w Want, s netcfg.Survey) netcfg.Config {
	var cfg netcfg.Config
	for _, f := range []netcfg.Family{netcfg.IPv4, netcfg.IPv6} {
		cfg.Rules = append(cfg.Rules, netcfg.Rule{Family: f, Priority: PriorityOverlay, Table: Table})
	}
	up := TUNUp(w, s)
	if w.Broadcasts {
		cfg.Routes = broadcastRoutes(w, up, Table)
	}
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
// OwnerRouteTable, re-applying on changes, every Backstop, and every
// RetryAfter while that fails. The guard follows the routes at each step, with
// a status of its own: its failure never undoes the routes or fails an
// Enforce.
type Enforcer struct {
	cfg   netcfg.Configurator
	guard Guard // nil: routes only
	log   *slog.Logger
	now   func() time.Time
	// changed is Changed's.
	changed chan struct{}

	// enforcing serializes Enforce and Close, which pause the watcher: so one
	// goroutine at a time uses the configurator and the guard, and the watcher
	// doesn't wade through an Apply's own tens of thousands of events.
	enforcing sync.Mutex
	closed    bool // set under enforcing and mu: Status reads it under mu
	stopWatch context.CancelFunc
	watching  chan struct{} // closed when the watcher has stopped

	// mu guards what Status and the watcher read; never held during an Apply.
	mu   sync.Mutex
	want *Want // last given
	// applied is the last Want whose routes went in, which stay while want's
	// fail. The guard is never wider than it nor than want (guardFor).
	applied *Want
	failing bool // the last Apply or re-Apply of want's routes failed
	// lastAttempt is when the last Apply or re-Apply of the routes ended.
	lastAttempt time.Time
	// unsupported: the OS can't enforce the table at all; nothing is retried.
	unsupported bool
	// guardUnsupported is terminal; guardFailing is retried every RetryAfter.
	guardFailing, guardUnsupported bool

	status dataplane.RouteTableStatus

	// Each failure retried every RetryAfter is limited on its own.
	guardWarn, reapplyWarn, watchWarn, guardWatchWarn warnLimit
	// corruptWarned are the corrupt route records the last survey found, each
	// warned of once.
	corruptWarned map[corruptSeen]bool
	// fullTunnels are the other full tunnels last warned of.
	fullTunnels []string
}

type Trigger string

const triggerEnforce Trigger = ""

const (
	TriggerChange   Trigger = "change"
	TriggerBackstop Trigger = "backstop"
	TriggerRetry    Trigger = "retry"
	TriggerResume   Trigger = "resume"
	TriggerGuard    Trigger = "guard"
)

func count(c *dataplane.RouteTableTriggers, t Trigger) {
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

const (
	debounce = 200 * time.Millisecond
	// Backstop re-applies even without an event: one dump of the table,
	// changing nothing when nothing changed.
	Backstop = time.Minute
	// RetryAfter re-applies while the last attempt failed.
	RetryAfter = 5 * time.Second
)

// Open enforces routes only. The Enforcer owns c; nothing is in place until
// the first Enforce.
func Open(c netcfg.Configurator, log *slog.Logger) *Enforcer {
	return OpenWithGuard(c, nil, log)
}

// OpenWithGuard is Open with g enforced along with the routes; it owns g too.
func OpenWithGuard(c netcfg.Configurator, g Guard, log *slog.Logger) *Enforcer {
	return openWithClock(c, g, log, time.Now)
}

func openWithClock(c netcfg.Configurator, g Guard, log *slog.Logger, now func() time.Time) *Enforcer {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	e := &Enforcer{cfg: c, guard: g, log: log, now: now, changed: make(chan struct{}, 1)}
	e.startWatching(false)
	return e
}

// New works in the calling thread's network namespace. errors.ErrUnsupported
// where netcfg has no adapter.
func New(g Guard, log *slog.Logger) (*Enforcer, error) {
	c, err := netcfg.New(netcfg.OwnerRouteTable)
	if err != nil {
		return nil, err
	}
	return OpenWithGuard(c, g, log), nil
}

// Clear removes what a crashed Enforcer of this host left. g is a fresh Guard,
// closed only while this process holds the route table's owner lock: otherwise
// the guard there may be a live run's, so it is left alone and the error
// returned.
func Clear(g Guard) error {
	return clearWith(func() (netcfg.Configurator, error) { return netcfg.New(netcfg.OwnerRouteTable) }, g)
}

func clearWith(open func() (netcfg.Configurator, error), g Guard) error {
	var held func() error
	if g != nil {
		held = g.Close
	}
	return netcfg.ClearWith(open, held)
}

// startWatching with check re-applies first, for what changed while it wasn't
// watching.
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

// pauseWatching lets a re-Apply the watcher started finish.
func (e *Enforcer) pauseWatching() {
	e.stopWatch()
	<-e.watching
}

// Enforce is all or nothing: on failure what was in place stays, and the
// watcher tries w again every RetryAfter. The guard's own failure shows only
// in Status.GuardError.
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

// apply runs with the watcher paused, or on it. Only the routes' failure is
// returned.
func (e *Enforcer) apply(ctx context.Context, w Want, trigger Trigger) error {
	again := trigger != triggerEnforce
	start := time.Now()
	s, err := e.cfg.Survey(ctx)
	var l Layout
	if err == nil {
		e.noteCorrupt(s)
		l = LayoutOf(runtime.GOOS, w, s)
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
	// None before the first routes go in: a first Apply that fails fails the
	// agent's start, whose Close removes any guard. One here would only reset
	// IPv6 flows on each retry.
	if held != nil {
		e.applyGuard(ctx, guardFor(*held, w))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status.Enforced = err == nil
	if again {
		count(&e.status.ReappliesBy, trigger)
	}
	if err != nil {
		e.status.Error = dataplane.RouteTableApplyFailed
		if again {
			e.status.Error = dataplane.RouteTableReapplyFailed
		}
		if errors.Is(err, errors.ErrUnsupported) {
			e.unsupported, e.status.Error = true, dataplane.RouteTableUnsupported
		}
		return fmt.Errorf("routetable: %w", err)
	}
	e.status.Error = ""
	// Whoever applied them, the routes are in: a re-apply failing next is a
	// failure of its own.
	e.logCleared(&e.reapplyWarn, "route table: the routes are in place again")
	if w.Mode != ModeLAN && !slices.Equal(s.FullTunnels, e.fullTunnels) {
		if e.fullTunnels = s.FullTunnels; len(s.FullTunnels) > 0 {
			e.log.Warn("route table: another VPN also routes everything into its adapter; thinkpol's routes go ahead of its, and if the internet or thinkpol's links don't work, turn one of the two off", "adapters", strings.Join(s.FullTunnels, ", "))
		}
	}
	if !TUNUp(w, s) {
		e.status.Enforced, e.status.Error = false, dataplane.RouteTableTUNDown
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

// guardFor is never wider than the routes in place (held) nor the rules
// (want). While want's routes fail, what held routes direct and the guard no
// longer exempts is refused, never leaked.
func guardFor(held, want Want) Exempt {
	g, w := GuardFor(held), GuardFor(want)
	g.Direct = g.Direct.Intersect(w.Direct)
	g.Upstreams = intersectUpstreams(g.Upstreams, w.Upstreams)
	g.Overlay = prefixes(slices.Concat(g.Overlay, w.Overlay))
	return g
}

// intersectUpstreams puts both through upstreams: b is binary-searched, so it
// must be sorted, and a's duplicates would repeat.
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

// corruptSeen identifies a record as a survey found it: one that comes back
// changed is another.
type corruptSeen struct {
	path, reason string
	modified     int64
}

// noteCorrupt warns of each record once while surveys keep finding it
// unchanged, and again once it comes back.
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
		e.status.GuardEnforced, e.status.GuardError = false, dataplane.RouteTableGuardUnsupported
		// Terminal: nothing retries the guard.
		e.warnTerminal(&e.guardWarn, "route table: the OS can't hold the leak guard; sockets bound to an interface aren't confined", err)
	default:
		if ctx.Err() == nil {
			// One cut short by its context says nothing of the guard.
			e.warnRetry(&e.guardWarn, "route table: applying the leak guard failed, retrying", err)
		}
		e.guardFailing = true
		e.status.GuardEnforced, e.status.GuardError = false, dataplane.RouteTableGuardFailed
	}
}

// Changed signals, coalesced, after each re-apply of the routes: the host's
// network may have changed, and with it what the rules should send direct.
func (e *Enforcer) Changed() <-chan struct{} { return e.changed }

// Status never waits for an Apply.
func (e *Enforcer) Status() dataplane.RouteTableStatus {
	e.mu.Lock()
	st, closed := e.status, e.closed
	e.mu.Unlock()
	by := st.ReappliesBy
	st.Reapplies = by.Change + by.Backstop + by.Retry + by.Resume + by.Guard
	if c, ok := e.cfg.(netcfg.EventCounter); ok && !closed {
		st.Events = dataplane.RouteTableEvents(c.WatchEvents())
	}
	return st
}

// Close removes the guard before the configurator lets go of the owner lock. A
// second Close touches nothing: the next run's live guard may be in its place
// by then.
func (e *Enforcer) Close() error {
	e.enforcing.Lock()
	defer e.enforcing.Unlock()
	if e.closed {
		return nil
	}
	e.pauseWatching()
	e.mu.Lock()
	e.closed = true
	e.want, e.applied, e.status = nil, nil, dataplane.RouteTableStatus{}
	e.mu.Unlock()
	var err error
	if e.guard != nil {
		err = e.guard.Close()
	}
	return errors.Join(err, e.cfg.Close())
}

// watch holds a burst while the routes fail, until RetryAfter has passed since
// the last attempt: a failing Apply's undo removes rules of ours, an event,
// which would otherwise retry it every debounce.
func (e *Enforcer) watch(ctx context.Context, check bool) {
	var w watches
	e.subscribe(ctx, &w)
	e.subscribeGuard(ctx, &w)
	if check {
		// Subscribed first, so nothing falls between the check and the events.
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

// watches are watch's subscriptions, the routes' (ch) and the guard's (gch),
// each subscribed again once rewatch or regwatch fires. A nil one is the
// backstop alone.
type watches struct {
	ch, gch           <-chan struct{}
	rewatch, regwatch <-chan time.Time
}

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

// retryIn is how long until the routes may be re-applied.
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

// settle waits out debounce from the first event of a burst: further events
// don't restart it, so a steady stream can't starve the retry. False if ctx
// ended.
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
	select {
	case e.changed <- struct{}{}:
	default:
	}
}

// reapplyGuard runs whether or not the routes' latest Apply failed: a failed
// Apply leaves the previous routes in place, and they need their guard.
func (e *Enforcer) reapplyGuard(ctx context.Context) {
	e.mu.Lock()
	held, want := e.applied, e.want
	e.mu.Unlock()
	if held == nil || want == nil || ctx.Err() != nil {
		return // no routes in place yet: nothing to guard
	}
	e.applyGuard(ctx, guardFor(*held, *want))
	e.mu.Lock()
	count(&e.status.ReappliesBy, TriggerGuard)
	e.mu.Unlock()
}
