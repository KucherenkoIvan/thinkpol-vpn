package netcfg

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// StateDir is under /private/var/db, which is root's alone all the way up
// (/var is a symlink, which trusteddir's walk would refuse). /var/run is
// root:daemon 0775 and not sticky: anyone of group daemon could rename a
// lock's directory away from under its holder, or swap it for a symlink.
const StateDir = "/private/var/db/thinkpol"

// LockDir holds each owner's lock and route record. Both outlive a reboot,
// which the routes don't, so a record of an earlier boot holds nothing.
const LockDir = StateDir + "/netcfg"

// routeFlag alone isn't ownership: other software uses the protocol flags too
// (RTF_PROTO1 is common among VPN clients, RTF_PROTO3 is the kernel's mark on
// cloned routes it expires). A route is an owner's only if it is in that
// owner's record as well.
const routeFlag = unix.RTF_PROTO2

func New(owner Owner) (Configurator, error) {
	if owner != OwnerOverlay && owner != OwnerRouteTable {
		return nil, fmt.Errorf("netcfg: %v on darwin: %w", owner, errors.ErrUnsupported)
	}
	k, err := openKernel()
	if err != nil {
		return nil, err
	}
	c, err := newDarwin(owner, k, LockDir)
	if err != nil {
		_ = k.close()
		return nil, err
	}
	return c, nil
}

type kroute struct {
	dst netip.Prefix
	// gw is the gateway's address (RTF_GATEWAY, or a reject route's loopback);
	// gwZone is the interface index of an IPv6 link-local one.
	gw     netip.Addr
	gwZone int
	// link is the interface index of an interface route's link-layer gateway
	// (`route add -interface`).
	link int
	// index is rtm_index.
	index int
	flags int
}

// ignored routes are the kernel's clones (neighbours, host caches), no one's
// to own: they inherit their parent's flags, routeFlag included.
func (r kroute) ignored() bool { return r.flags&unix.RTF_WASCLONED != 0 }

// rkey is a route's identity: its destination and, for a scoped route, its
// interface's index (0: unscoped).
type rkey struct {
	dst   netip.Prefix
	scope int
}

func unscoped(dst netip.Prefix) rkey { return rkey{dst: dst} }

func (k rkey) String() string {
	if k.scope == 0 {
		return k.dst.String()
	}
	return fmt.Sprintf("%v scope %d", k.dst, k.scope)
}

func (r kroute) key() rkey {
	if r.flags&unix.RTF_IFSCOPE != 0 {
		return rkey{dst: r.dst, scope: r.index}
	}
	return unscoped(r.dst)
}

func (r kroute) String() string {
	s := r.dst.String()
	switch {
	case r.flags&unix.RTF_REJECT != 0:
		s = "reject " + s
	case r.gw.IsValid():
		s += " via " + r.gw.String()
	case r.link != 0:
		s += fmt.Sprintf(" link#%d", r.link)
	}
	return s
}

type kifc struct {
	name              string
	index, mtu        int
	up, p2p, loopback bool
}

type kernel interface {
	routes() ([]kroute, error)
	// add fails with EEXIST for an existing route with its identity.
	add(kroute) error
	// del fails with ESRCH if there is no route with r's identity.
	del(r kroute) error
	// change is RTM_CHANGE; ESRCH if there is no route with r's identity.
	change(r kroute) error
	interfaces() ([]kifc, error)
	addrs(index int) ([]netip.Prefix, error)
	addAddr(ifc kifc, p netip.Prefix) error
	delAddr(ifc kifc, p netip.Prefix) error
	setMTU(name string, mtu int) error
	setUp(name string, up bool) error
	// watch's channel closes when ctx ends or watching fails.
	watch(ctx context.Context, events *watchTally) (<-chan struct{}, error)
	close() error
}

type darwinConfigurator struct {
	mu     sync.Mutex
	k      kernel
	owner  Owner
	dir    *os.File
	boot   string
	booted time.Time // older corrupt records go unreported
	lock   *ownerLock
	closed bool

	// owned are the routes this owner has, or may have while an Apply runs, in
	// the kernel; the record is its copy on disk, read only at start.
	owned map[rkey]bool
	// pinned are routes an Apply's undo failed to remove: they stay in the
	// record, whatever the write-ahead's undo says.
	pinned map[rkey]bool
	links  ledger
	events watchTally
}

// newDarwin requires path and everything above it to pass trusteddir, since
// the record decides which routes are deleted. With a corrupt record it starts
// owning nothing: the routes it named are never removed on a guess.
func newDarwin(owner Owner, k kernel, path string) (*darwinConfigurator, error) {
	boot, err := trusteddir.BootSession()
	if err != nil {
		return nil, fmt.Errorf("netcfg: %v: %w", owner, err)
	}
	dir, err := trusteddir.Make(path)
	if err != nil {
		return nil, fmt.Errorf("netcfg: %v: %w", owner, err)
	}
	lock, err := lockOwner(dir, owner)
	if err != nil {
		_ = dir.Close()
		return nil, fmt.Errorf("netcfg: %v: %w", owner, err)
	}
	clearSetAside(dir, owner, boot)
	owned, err := readRecord(dir, recordName(owner), boot)
	if isCorrupt(err) {
		if aerr := setAside(dir, owner, boot); aerr != nil {
			err = fmt.Errorf("%w; setting it aside: %w", err, aerr)
		} else {
			owned, err = make(map[rkey]bool), nil
		}
	}
	if err != nil {
		_ = lock.release()
		_ = dir.Close()
		return nil, fmt.Errorf("netcfg: reading %v's route record: %w", owner, err)
	}
	return &darwinConfigurator{
		k: k, owner: owner, dir: dir, boot: boot, booted: bootTime(), lock: lock, owned: owned, pinned: make(map[rkey]bool),
		links: newLedger(),
	}, nil
}

func checkDarwin(cfg Config) error {
	if len(cfg.Rules) > 0 {
		return fmt.Errorf("netcfg: policy rules on darwin: %w", errors.ErrUnsupported)
	}
	for _, r := range cfg.Routes {
		switch {
		case r.Scope != "" && r.Interface != "" && r.Interface != r.Scope:
			return fmt.Errorf("netcfg: route %v: a scoped route leaves through its scope's interface", r)
		case r.Table != 0:
			return fmt.Errorf("netcfg: route %v: tables on darwin: %w", r, errors.ErrUnsupported)
		case r.Metric != 0:
			return fmt.Errorf("netcfg: route %v: metrics on darwin: %w", r, errors.ErrUnsupported)
		case r.Type == RouteThrow:
			return fmt.Errorf("netcfg: route %v: throw routes on darwin: %w", r, errors.ErrUnsupported)
		case r.Dst.Bits() == 0:
			// The OS's own default routes would conflict; split routes
			// (0.0.0.0/1 + 128.0.0.0/1) take their place.
			return fmt.Errorf("netcfg: route %v: a default route on darwin: %w", r, errors.ErrUnsupported)
		}
	}
	return nil
}

func (c *darwinConfigurator) Apply(ctx context.Context, cfg Config) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrClosed
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := checkDarwin(cfg); err != nil {
		return err
	}
	clear(c.pinned)
	var undo undoLog
	err := c.apply(ctx, cfg, &undo)
	if err != nil {
		if uerr := undo.run(); uerr != nil {
			err = fmt.Errorf("%w; undoing it also failed: %w", err, uerr)
		}
	}
	if serr := c.saveRecord(); serr != nil && err == nil {
		err = serr
	}
	return err
}

type view struct {
	routes map[rkey]kroute // not cloned
	ifcs   map[string]kifc
	byIdx  map[int]kifc
}

func (c *darwinConfigurator) view() (view, error) {
	rs, err := c.k.routes()
	if err != nil {
		return view{}, fmt.Errorf("netcfg: list routes: %w", err)
	}
	v := view{routes: make(map[rkey]kroute), ifcs: make(map[string]kifc), byIdx: make(map[int]kifc)}
	for _, r := range rs {
		if !r.ignored() && r.dst.IsValid() {
			v.routes[r.key()] = r
		}
	}
	ifcs, err := c.k.interfaces()
	if err != nil {
		return view{}, fmt.Errorf("netcfg: list interfaces: %w", err)
	}
	for _, i := range ifcs {
		v.ifcs[i.name], v.byIdx[i.index] = i, i
	}
	return v, nil
}

func (c *darwinConfigurator) ours(r kroute) bool {
	return r.flags&routeFlag != 0 && c.owned[r.key()]
}

func (c *darwinConfigurator) apply(ctx context.Context, cfg Config, u *undoLog) error {
	v, err := c.view()
	if err != nil {
		return err
	}
	// Recorded routes that aren't there any more: a crashed predecessor's,
	// gone with an interface.
	for k := range c.owned {
		if r, ok := v.routes[k]; !ok || r.flags&routeFlag == 0 {
			c.forget(k, u)
		}
	}

	ops := viewLinks{k: c.k, v: v}
	kept, err := c.links.configure(ctx, ops, cfg.Interfaces, u)
	if err != nil {
		return err
	}
	routes := slices.Clone(cfg.Routes)
	for _, ifc := range cfg.Interfaces {
		routes = append(routes, c.connected(v, v.ifcs[ifc.Name], ifc)...)
	}
	p, err := c.planRoutes(v, routes)
	if err != nil {
		return err
	}
	if err := c.writeAhead(p, u); err != nil {
		return err
	}
	if err := c.reconcileRoutes(ctx, v, p, u); err != nil {
		return err
	}
	return c.links.release(ops, kept, u)
}

type routePlan struct {
	routes  []Route
	wants   []kroute
	desired map[rkey]bool
	// prior is the record before this Apply: ownership is decided on it.
	prior map[rkey]bool
}

func (p routePlan) ours(r kroute) bool { return r.flags&routeFlag != 0 && p.prior[r.key()] }

// planRoutes finds conflicts before anything is recorded: the record must
// never name another's route.
func (c *darwinConfigurator) planRoutes(v view, routes []Route) (routePlan, error) {
	p := routePlan{routes: routes, desired: make(map[rkey]bool, len(routes)), wants: make([]kroute, len(routes))}
	for i, r := range routes {
		want, err := c.toKernel(v, r)
		if err != nil {
			return p, err
		}
		if p.desired[want.key()] {
			return p, fmt.Errorf("netcfg: route %v: another route has the same destination", r)
		}
		p.desired[want.key()], p.wants[i] = true, want
	}
	p.prior = maps.Clone(c.owned)
	for i, r := range routes {
		if cur, ok := v.routes[p.wants[i].key()]; ok && !p.ours(cur) {
			return p, fmt.Errorf("%w: route %v: another owner's or a foreign route has the same destination (%v)", ErrConflict, r, cur)
		}
	}
	return p, nil
}

// writeAhead records every route before any is added, so a crash halfway
// leaves none unrecorded.
func (c *darwinConfigurator) writeAhead(p routePlan, u *undoLog) error {
	for k := range p.desired {
		if !c.owned[k] {
			c.owned[k] = true
			u.push(func() error {
				if !c.pinned[k] {
					delete(c.owned, k)
				}
				return nil
			})
		}
	}
	return c.saveRecord()
}

func (c *darwinConfigurator) reconcileRoutes(ctx context.Context, v view, p routePlan, u *undoLog) error {
	for i, r := range p.routes {
		if err := ctx.Err(); err != nil {
			return err
		}
		want := p.wants[i]
		if cur, ok := v.routes[want.key()]; ok {
			if sameRoute(cur, want) {
				continue
			}
			if sameKind(cur, want) {
				if err := c.changeRoute(cur, want, u); err == nil {
					continue
				}
				// The kernel wouldn't change it in place: delete and add.
			}
			if err := c.delRoute(cur, u); err != nil {
				return err
			}
		}
		if err := c.addRoute(r, want, u); err != nil {
			return err
		}
	}
	// Dropped from the config, or a dead predecessor's leftovers.
	for k := range c.owned {
		if p.desired[k] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if cur, ok := v.routes[k]; ok && p.ours(cur) {
			if err := c.delRoute(cur, u); err != nil {
				return err
			}
		}
		c.forget(k, u)
	}
	return nil
}

// connected are the routes for the networks of a utun's addresses: macOS
// routes only the peer address. They are each network's two halves, so that a
// route for the whole network, such as route-table enforcement's reject route
// that outlives the utun, can sit behind them.
func (c *darwinConfigurator) connected(v view, l kifc, ifc Interface) []Route {
	if !l.p2p {
		return nil
	}
	var out []Route
	for _, p := range ifc.Addrs {
		dst := p.Masked()
		if dst.Bits() == p.Addr().BitLen() {
			continue
		}
		if r, ok := v.routes[unscoped(dst)]; ok && !c.ours(r) && r.flags&unix.RTF_GATEWAY == 0 && (r.link == l.index || r.index == l.index) {
			continue // the kernel's (or another's) route into it does
		}
		for _, h := range ConnectedRoutes(dst) {
			out = append(out, Route{Dst: h, Interface: l.name})
		}
	}
	return out
}

// loopback is a reject route's gateway, as route(8) makes them.
func loopback(f Family) netip.Addr {
	if f == IPv4 {
		return netip.AddrFrom4([4]byte{127, 0, 0, 1})
	}
	return netip.IPv6Loopback()
}

func (c *darwinConfigurator) toKernel(v view, r Route) (kroute, error) {
	k := kroute{dst: r.Dst, flags: unix.RTF_UP | unix.RTF_STATIC | routeFlag}
	if r.Dst.Bits() == r.Dst.Addr().BitLen() {
		k.flags |= unix.RTF_HOST
	}
	index := 0
	ifc := r.Interface
	if r.Scope != "" {
		ifc = r.Scope
	}
	if ifc != "" {
		l, ok := v.ifcs[ifc]
		if !ok {
			return kroute{}, fmt.Errorf("netcfg: route %v: interface %s: %w", r, ifc, errNoInterface)
		}
		index = l.index
	}
	if r.Scope != "" {
		k.flags |= unix.RTF_IFSCOPE
	}
	switch {
	case r.Type == RouteUnreachable:
		k.flags |= unix.RTF_REJECT | unix.RTF_GATEWAY
		k.gw = loopback(r.Family())
	case r.Gateway.IsValid():
		k.flags |= unix.RTF_GATEWAY
		k.gw = r.Gateway
		if r.Gateway.Is6() && (r.Gateway.IsLinkLocalUnicast() || r.Gateway.IsLinkLocalMulticast()) {
			k.gwZone = index
		}
	default:
		k.link = index
	}
	k.index = index
	return k, nil
}

// sameRoute ignores flags the kernel adds on its own (cloning, global).
func sameRoute(kr, want kroute) bool {
	const kind = unix.RTF_REJECT | unix.RTF_GATEWAY | unix.RTF_HOST | unix.RTF_BLACKHOLE
	if kr.flags&kind != want.flags&kind || kr.gw != want.gw {
		return false
	}
	if want.gwZone != 0 && kr.gwZone != want.gwZone {
		return false
	}
	if want.link != 0 {
		link := kr.link
		if link == 0 {
			link = kr.index
		}
		return link == want.link
	}
	return true
}

func (c *darwinConfigurator) addRoute(r Route, k kroute, u *undoLog) error {
	if err := c.k.add(k); err != nil {
		if exists(err) {
			delete(c.owned, k.key()) // whoever's it is, it isn't ours
			return fmt.Errorf("%w: route %v: another owner's or a foreign route has the same destination", ErrConflict, r)
		}
		return fmt.Errorf("netcfg: add route %v: %w", r, err)
	}
	c.owned[k.key()] = true
	u.push(func() error {
		if err := c.k.del(k); err != nil && !gone(err) {
			c.pinned[k.key()] = true // still there, still ours: Close or the next Apply removes it
			return fmt.Errorf("netcfg: remove route %v: %w", r, err)
		}
		return nil
	})
	return nil
}

// changeRoute uses RTM_CHANGE, so traffic never falls through to the next
// route meanwhile.
func (c *darwinConfigurator) changeRoute(kr, want kroute, u *undoLog) error {
	if err := c.k.change(want); err != nil {
		return err
	}
	u.push(func() error { return c.k.change(kr) })
	return nil
}

func sameKind(a, b kroute) bool {
	const kind = unix.RTF_REJECT | unix.RTF_GATEWAY | unix.RTF_HOST | unix.RTF_BLACKHOLE
	return a.flags&kind == b.flags&kind
}

func (c *darwinConfigurator) delRoute(kr kroute, u *undoLog) error {
	err := c.k.del(kr)
	if gone(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("netcfg: remove route %v: %w", kr, err)
	}
	u.push(func() error { return c.k.add(kr) })
	return nil
}

func (c *darwinConfigurator) forget(k rkey, u *undoLog) {
	if !c.owned[k] {
		return
	}
	delete(c.owned, k)
	u.push(func() error { c.owned[k] = true; return nil })
}

func (c *darwinConfigurator) DefaultRoute(ctx context.Context, f Family) (Route, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return Route{}, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return Route{}, err
	}
	v, err := c.view()
	if err != nil {
		return Route{}, err
	}
	thinkpol, _, err := c.thinkpolRoutes()
	if err != nil {
		return Route{}, err
	}
	return defaultRoute(v, thinkpol, f)
}

// thinkpolRoutes are the identities every owner holds. A record that can't be
// read is an error, not an empty record; a corrupt one holds nothing.
func (c *darwinConfigurator) thinkpolRoutes() (out map[rkey]bool, corrupt []CorruptRecord, err error) {
	out = maps.Clone(c.owned)
	for _, o := range Owners {
		if o == c.owner {
			continue
		}
		rec, why, err := c.recordOf(o)
		if err != nil {
			return nil, nil, fmt.Errorf("netcfg: reading %v's route record: %w", o, err)
		}
		if why != nil {
			if r, ok := corruptRecord(c.dir, recordName(o), c.boot, c.booted, why); ok {
				corrupt = append(corrupt, r)
			}
		}
		maps.Copy(out, rec)
	}
	return out, corrupt, nil
}

// recordOf is another owner's record. A corrupt one holds nothing (why says
// why it is corrupt), so o's routes count as foreign. It is never touched:
// only o's configurator may, under its own lock.
func (c *darwinConfigurator) recordOf(o Owner) (rec map[rkey]bool, why, err error) {
	rec, err = readRecord(c.dir, recordName(o), c.boot)
	if isCorrupt(err) {
		return map[rkey]bool{}, err, nil
	}
	return rec, nil, err
}

func isThinkpol(r kroute, thinkpol map[rkey]bool) bool {
	return r.flags&routeFlag != 0 && thinkpol[r.key()]
}

func usable(r kroute) bool {
	return r.flags&unix.RTF_UP != 0 && r.flags&(unix.RTF_REJECT|unix.RTF_BLACKHOLE) == 0
}

// defaultRoute is the primary service's, which macOS keeps unscoped; the
// others' are scoped to their interfaces.
func defaultRoute(v view, thinkpol map[rkey]bool, f Family) (Route, error) {
	dst := netip.PrefixFrom(netip.IPv4Unspecified(), 0)
	if f == IPv6 {
		dst = netip.PrefixFrom(netip.IPv6Unspecified(), 0)
	}
	r, ok := v.routes[unscoped(dst)]
	if !ok || !usable(r) || isThinkpol(r, thinkpol) {
		return Route{}, fmt.Errorf("%w (%v)", ErrNoDefaultRoute, f)
	}
	return routeOf(v, r), nil
}

func routeOf(v view, r kroute) Route {
	out := Route{Dst: r.dst}
	if r.flags&unix.RTF_GATEWAY != 0 && r.gw.IsValid() {
		out.Gateway = r.gw
	}
	idx := r.index
	if !out.Gateway.IsValid() && r.link != 0 {
		idx = r.link
	}
	if l, ok := v.byIdx[idx]; ok {
		out.Interface = l.name
	}
	if r.flags&unix.RTF_REJECT != 0 {
		out = Route{Dst: r.dst, Type: RouteUnreachable}
	}
	return out
}

// Survey leaves out of Routes what leaks nothing: loopback's routes, reject
// and blackhole routes, the kernel's clones, local and broadcast entries, and
// ICMP redirects' host routes.
func (c *darwinConfigurator) Survey(ctx context.Context) (Survey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return Survey{}, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return Survey{}, err
	}
	v, err := c.view()
	if err != nil {
		return Survey{}, err
	}
	thinkpol, corrupt, err := c.thinkpolRoutes()
	if err != nil {
		return Survey{}, err
	}
	s := survey(v, thinkpol)
	// A record its owner sets aside meanwhile may be counted twice, until the
	// next survey; the other order would miss it instead.
	for _, o := range Owners {
		if r, ok := corruptRecord(c.dir, setAsideName(o, c.boot), c.boot, c.booted, nil); ok {
			s.CorruptRecords = append(s.CorruptRecords, r)
		}
	}
	s.CorruptRecords = append(s.CorruptRecords, corrupt...)
	return s, nil
}

func survey(v view, thinkpol map[rkey]bool) Survey {
	var s Survey
	for _, l := range v.ifcs {
		s.Links = append(s.Links, Link{Name: l.name, Up: l.up})
	}
	slices.SortFunc(s.Links, func(a, b Link) int { return strings.Compare(a.Name, b.Name) })
	for _, f := range []Family{IPv4, IPv6} {
		if d, err := defaultRoute(v, thinkpol, f); err == nil {
			s.Defaults = append(s.Defaults, d)
		}
	}
	const skip = unix.RTF_REJECT | unix.RTF_BLACKHOLE | unix.RTF_LOCAL | unix.RTF_BROADCAST
	for _, r := range v.routes {
		if r.flags&routeFlag != 0 && !thinkpol[r.key()] {
			s.UnownedRoutes++
		}
		if r.key().scope != 0 {
			// Only sockets bound to its interface use a scoped route.
			if !isThinkpol(r, thinkpol) {
				if l, ok := v.byIdx[r.index]; ok {
					s.HeldScoped = append(s.HeldScoped, Route{Dst: r.dst, Scope: l.name})
				}
			}
			continue
		}
		if !isThinkpol(r, thinkpol) {
			s.Held = append(s.Held, r.dst)
		}
		if r.dst.Bits() == 0 || isThinkpol(r, thinkpol) || r.flags&skip != 0 || r.flags&unix.RTF_UP == 0 {
			continue
		}
		if r.flags&unix.RTF_DYNAMIC != 0 && r.flags&unix.RTF_HOST != 0 {
			continue // an ICMP redirect's: only for destinations already routed by that gateway
		}
		idx := r.index
		if r.link != 0 {
			idx = r.link
		}
		if l, ok := v.byIdx[idx]; ok && l.loopback {
			continue
		}
		if r.flags&unix.RTF_GATEWAY == 0 && r.flags&unix.RTF_CLONING != 0 {
			s.OnLink = append(s.OnLink, r.dst)
			continue
		}
		s.Routes = append(s.Routes, routeOf(v, r))
	}
	slices.SortFunc(s.OnLink, comparePrefixes)
	slices.SortFunc(s.Held, comparePrefixes)
	slices.SortFunc(s.Routes, func(a, b Route) int { return comparePrefixes(a.Dst, b.Dst) })
	return s
}

func comparePrefixes(a, b netip.Prefix) int {
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c
	}
	return a.Bits() - b.Bits()
}

func (c *darwinConfigurator) Watch(ctx context.Context) (<-chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrClosed
	}
	ch, err := c.k.watch(ctx, &c.events)
	if err != nil {
		return nil, fmt.Errorf("netcfg: watch routes: %w", err)
	}
	return ch, nil
}

var _ EventCounter = (*darwinConfigurator)(nil)

func (c *darwinConfigurator) WatchEvents() WatchEvents { return c.events.events() }

func (c *darwinConfigurator) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lock == nil {
		return nil
	}
	c.closed = true
	// Whatever happens, the owner's place is freed: a caller drops a
	// configurator that failed to close, and the record lets the owner's next
	// one take over what is left.
	defer func() {
		_ = c.k.close()
		_ = c.lock.release()
		_ = c.dir.Close()
		c.lock = nil
	}()
	v, err := c.view()
	if err != nil {
		return err
	}
	var errs []error
	for k := range c.owned {
		r, ok := v.routes[k]
		if ok && c.ours(r) {
			if err := c.delRoute(r, nil); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		delete(c.owned, k)
	}
	errs = append(errs, c.links.closeAll(viewLinks{k: c.k, v: v})...)
	if err := c.saveRecord(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...) // what's left stays recorded for the next configurator
}

func (c *darwinConfigurator) saveRecord() error {
	if err := writeRecord(c.dir, recordName(c.owner), c.boot, c.owned); err != nil {
		return fmt.Errorf("netcfg: record of %v's routes: %w", c.owner, err)
	}
	return nil
}

// viewLinks answers from the view one Apply or Close took.
type viewLinks struct {
	k kernel
	v view
}

func (o viewLinks) ifc(index int) (kifc, error) {
	if l, ok := o.v.byIdx[index]; ok {
		return l, nil
	}
	return kifc{}, errNoInterface
}

func (l kifc) state() linkState {
	return linkState{name: l.name, index: l.index, mtu: l.mtu, up: l.up}
}

func (o viewLinks) linkByName(name string) (linkState, error) {
	l, ok := o.v.ifcs[name]
	if !ok {
		return linkState{}, fmt.Errorf("netcfg: interface %s: %w", name, errNoInterface)
	}
	return l.state(), nil
}

func (o viewLinks) linkByIndex(index int) (linkState, error) {
	l, err := o.ifc(index)
	return l.state(), err
}

func (o viewLinks) setMTU(l linkState, mtu int) error       { return o.k.setMTU(l.name, mtu) }
func (o viewLinks) setUp(l linkState, up bool) error        { return o.k.setUp(l.name, up) }
func (o viewLinks) addrs(index int) ([]netip.Prefix, error) { return o.k.addrs(index) }

func (o viewLinks) addAddr(index int, p netip.Prefix) error {
	l, err := o.ifc(index)
	if err != nil {
		return err
	}
	return o.k.addAddr(l, p)
}

func (o viewLinks) delAddr(index int, p netip.Prefix) error {
	l, err := o.ifc(index)
	if err != nil {
		return err
	}
	return o.k.delAddr(l, p)
}

func exists(err error) bool { return errors.Is(err, unix.EEXIST) }

var errNoInterface = errors.New("no such interface")

func gone(err error) bool {
	return errors.Is(err, errNoInterface) || errors.Is(err, unix.ESRCH) || errors.Is(err, unix.ENOENT) ||
		errors.Is(err, unix.ENXIO) || errors.Is(err, unix.EADDRNOTAVAIL) || errors.Is(err, unix.ENODEV)
}
