//go:build darwin || windows || (linux && !android)

package netcfg

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"slices"
	"strings"
	"sync"
)

// The Windows adapter's deciding half, built on every desktop OS so that its
// tests run on each. kernel_windows.go is the other half.

type winRoute struct {
	dst netip.Prefix
	// gw is unspecified for an on-link route.
	gw     netip.Addr
	index  int
	metric uint32
	// system: Windows' own (an address's entry, multicast), not one a program
	// added.
	system bool
}

// winKey: Windows keeps a route per interface and gateway to one destination,
// and takes the lowest metric.
type winKey struct {
	dst   netip.Prefix
	gw    netip.Addr
	index int
}

func (r winRoute) key() winKey { return winKey{r.dst, r.gw, r.index} }

var everybody = netip.MustParsePrefix("255.255.255.255/32")

// behind is a metric that puts a route for everybody after any other adapter's.
const behind = 5000

// multicast counts 255.255.255.255 in. Put back by us, such a route isn't system.
func (r winRoute) multicast() bool {
	return r.dst.Addr().IsMulticast() || r.dst == everybody
}

func (r winRoute) String() string {
	return fmt.Sprintf("%v via %v on interface %d metric %d", r.dst, r.gw, r.index, r.metric)
}

type winIfc struct {
	name  string
	index int
	// mtu is what both families have, or 0 where they differ and shouldn't.
	mtu int
	up  bool
	// connected: it has a carrier. Windows may keep the routes of one that
	// hasn't.
	connected, loopback bool
	// ours: the adapter the agent made, by its GUID (AdapterGUID).
	ours bool
	// metric4 and metric6 are what Windows adds to a route's own metric.
	metric4, metric6 uint32
}

func (i winIfc) metric(f Family) uint32 {
	if f == IPv6 {
		return i.metric6
	}
	return i.metric4
}

// winKernel's errors name the call. One for an address or a route that is gone
// satisfies gone, one for an address that is there already exists.
type winKernel interface {
	interfaces() ([]winIfc, error)
	routes() ([]winRoute, error)
	addRoute(winRoute) error
	delRoute(winRoute) error
	setMetric(r winRoute, metric uint32) error
	// addrs leaves out link-local addresses, which are Windows' own.
	addrs(index int) ([]netip.Prefix, error)
	addAddr(index int, p netip.Prefix) error
	delAddr(index int, p netip.Prefix) error
	setMTU(index, mtu int) error
	// watch's channel closes when ctx ends.
	watch(ctx context.Context, events *watchTally) (<-chan struct{}, error)
}

// uplinkMetric is the metric of thinkpol's routes outside its adapter, and how
// they are told from another program's, after a crash too: the number Linux's
// table and mark have. Nothing of its own needs a low one: a direct route wins
// by its length.
const uplinkMetric = 0x7470

// windowsConfigurator tells its own by the adapter: the agent made it, so the
// overlay's owner has every address there, and the route table's every route a
// program added; those outside it, by uplinkMetric. Neither needs a record.
type windowsConfigurator struct {
	mu     sync.Mutex
	k      winKernel
	owner  Owner
	lock   io.Closer // nil once closed
	links  ledger
	events watchTally
	// multicast are the routes NoMulticast took off our adapters.
	multicast map[winKey]winRoute
	// adopted: what a dead agent left on our adapter is in links.
	adopted bool
}

func newWindows(owner Owner, k winKernel, lock io.Closer) *windowsConfigurator {
	return &windowsConfigurator{k: k, owner: owner, lock: lock, links: newLedger(), multicast: map[winKey]winRoute{}}
}

func (c *windowsConfigurator) check(cfg Config) error {
	if len(cfg.Rules) > 0 {
		return fmt.Errorf("netcfg: policy rules on windows: %w", errors.ErrUnsupported)
	}
	for _, r := range cfg.Routes {
		if c.owner != OwnerRouteTable || r.Interface == "" || r != (Route{Dst: r.Dst, Interface: r.Interface, Gateway: r.Gateway}) {
			return fmt.Errorf("netcfg: %v's route %v: on windows only the route table's, by interface and gateway: %w", c.owner, r, errors.ErrUnsupported)
		}
	}
	return nil
}

func (c *windowsConfigurator) Apply(ctx context.Context, cfg Config) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lock == nil {
		return ErrClosed
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := c.check(cfg); err != nil {
		return err
	}
	var undo undoLog
	err := c.apply(ctx, cfg, &undo)
	if err != nil {
		if uerr := undo.run(); uerr != nil {
			err = fmt.Errorf("%w; undoing it also failed: %w", err, uerr)
		}
	}
	return err
}

type winView struct {
	routes map[winKey]winRoute
	ifcs   []winIfc
}

func (v winView) ifc(match func(winIfc) bool) (winIfc, error) {
	if i := slices.IndexFunc(v.ifcs, match); i >= 0 {
		return v.ifcs[i], nil
	}
	return winIfc{}, errNoInterface
}

func (v winView) byIndex(index int) (winIfc, error) {
	return v.ifc(func(i winIfc) bool { return i.index == index })
}

func (v winView) byName(name string) (winIfc, error) {
	l, err := v.ifc(func(i winIfc) bool { return strings.EqualFold(i.name, name) })
	if err != nil {
		return l, fmt.Errorf("netcfg: interface %s: %w", name, err)
	}
	return l, nil
}

func (c *windowsConfigurator) view() (winView, error) {
	v := winView{routes: map[winKey]winRoute{}}
	var err error
	if v.ifcs, err = c.k.interfaces(); err != nil {
		return v, fmt.Errorf("netcfg: list interfaces: %w", err)
	}
	rs, err := c.k.routes()
	if err != nil {
		return v, fmt.Errorf("netcfg: list routes: %w", err)
	}
	for _, r := range rs {
		v.routes[r.key()] = r
	}
	return v, nil
}

// ownRoute is whether r is this owner's.
func (c *windowsConfigurator) ownRoute(v winView, r winRoute) bool {
	if c.owner != OwnerRouteTable || r.system || r.multicast() {
		return false
	}
	l, err := v.byIndex(r.index)
	return r.metric == uplinkMetric || err == nil && l.ours
}

func (c *windowsConfigurator) apply(ctx context.Context, cfg Config, u *undoLog) error {
	v, err := c.view()
	if err != nil {
		return err
	}
	ops := winLinks{k: c.k, v: v}
	if err := c.adopt(ops); err != nil {
		return err
	}
	kept, err := c.links.configure(ctx, ops, cfg.Interfaces, u)
	if err != nil {
		return err
	}
	if c.owner == OwnerRouteTable {
		if err := c.routeMulticast(v, !cfg.NoMulticast, u); err != nil {
			return err
		}
	}
	p, err := planRoutes(cfg.Routes, v.routes, func(r winRoute) bool { return c.ownRoute(v, r) },
		func(r Route) (winRoute, error) {
			l, err := v.byName(r.Interface)
			if r.Gateway.IsValid() {
				return winRoute{dst: r.Dst, gw: r.Gateway, index: l.index, metric: uplinkMetric}, err
			}
			if err == nil && !l.ours {
				err = fmt.Errorf("netcfg: route %v: %s is not thinkpol's adapter: %w", r, r.Interface, ErrConflict)
			}
			gw := netip.IPv4Unspecified()
			if r.Family() == IPv6 {
				gw = netip.IPv6Unspecified()
			}
			return winRoute{dst: r.Dst, gw: gw, index: l.index}, err
		})
	if err != nil {
		return err
	}
	if err := p.carryOut(ctx, c, func(cur, want winRoute) bool { return cur == want }, u); err != nil {
		return err
	}
	return c.links.release(ops, kept, u)
}

// routeMulticast remembers what it takes off: Windows makes those routes only with an
// adapter or an address. The one for 255.255.255.255 stays, behind the others': without
// Windows' own, a program hears nothing sent there.
func (c *windowsConfigurator) routeMulticast(v winView, on bool, u *undoLog) error {
	if on {
		for k, r := range c.multicast {
			if cur, ok := v.routes[k]; ok {
				if err := c.setMetric(cur, r.metric, u); err != nil {
					return err
				}
				continue
			}
			if err := c.addRoute(Route{Dst: r.dst}, r, u); err != nil && !gone(err) {
				return err
			}
		}
		return nil
	}
	for k, r := range v.routes {
		if l, err := v.byIndex(r.index); err != nil || !l.ours || !r.multicast() {
			continue
		}
		if r.dst == everybody {
			if r.metric != behind {
				c.multicast[k] = r
			}
			if err := c.setMetric(r, behind, u); err != nil {
				return err
			}
			continue
		}
		c.multicast[k] = r
		if err := c.delRoute(r, u); err != nil {
			return err
		}
	}
	return nil
}

// adopt takes over, once, the addresses on an adapter of ours that outlived its
// agent. Later ones are whoever's put them there.
func (c *windowsConfigurator) adopt(ops winLinks) error {
	if c.adopted || c.owner != OwnerOverlay {
		return nil
	}
	for _, l := range ops.v.ifcs {
		if !l.ours {
			continue
		}
		addrs, err := ops.addrs(l.index)
		if err != nil {
			return fmt.Errorf("netcfg: addresses of %s: %w", l.name, err)
		}
		for _, p := range addrs {
			c.links.ownedAddrs[addrKey{l.name, p}] = l.index
		}
	}
	c.adopted = true
	return nil
}

func (c *windowsConfigurator) addRoute(r Route, want winRoute, u *undoLog) error {
	if err := c.k.addRoute(want); err != nil {
		if exists(err) {
			return fmt.Errorf("%w: route %v: %w", ErrConflict, r, err)
		}
		return fmt.Errorf("netcfg: add route %v: %w", r, err)
	}
	u.push(func() error {
		if err := c.k.delRoute(want); err != nil && !gone(err) {
			return fmt.Errorf("netcfg: remove route %v: %w", r, err)
		}
		return nil
	})
	return nil
}

func (c *windowsConfigurator) changeRoute(_, _ winRoute, _ *undoLog) error {
	return errors.ErrUnsupported // only its metric could differ
}

func (c *windowsConfigurator) delRoute(cur winRoute, u *undoLog) error {
	err := c.k.delRoute(cur)
	if gone(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("netcfg: remove route %v: %w", cur, err)
	}
	u.push(func() error { return c.k.addRoute(cur) })
	return nil
}

func (c *windowsConfigurator) setMetric(cur winRoute, metric uint32, u *undoLog) error {
	if cur.metric == metric {
		return nil
	}
	if err := c.k.setMetric(cur, metric); gone(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("netcfg: metric %d of route %v: %w", metric, cur, err)
	}
	u.push(func() error { return c.k.setMetric(cur, cur.metric) })
	return nil
}

// ways are the routes that lead out of the machine. A dialled connection (PPPoE) and
// a VPN have a default route without a gateway; a VPN's others have none either, and
// aren't Windows' own.
func (v winView) ways() []wayOut {
	var out []wayOut
	for _, r := range v.routes {
		l, err := v.byIndex(r.index)
		bare := r.gw.IsUnspecified()
		if err != nil || !l.connected || l.ours || !r.system && (r.metric == uplinkMetric || bare && r.dst.Bits() > 0) {
			continue
		}
		out = append(out, wayOut{Route: winRouteOf(r, l), index: r.index, tunnel: bare && r.dst.Bits() == 0,
			metric: winMetric(r.metric, l.metric(FamilyOf(r.dst.Addr())))})
	}
	return out
}

// uplink is a family's default route, for what isn't a link: another VPN's IPv6 one
// does for that beside an IPv4 network.
func (v winView) uplink(f Family) (Route, int, error) {
	ways := slices.DeleteFunc(v.ways(), func(w wayOut) bool { return FamilyOf(w.Dst.Addr()) != f })
	return wayTo(unspecified(f), physicalWays(ways))
}

func winRouteOf(r winRoute, l winIfc) Route {
	out := Route{Dst: r.dst, Interface: l.name}
	if !r.gw.IsUnspecified() {
		out.Gateway = r.gw
	}
	return out
}

// DefaultRoute: Survey has the same, and nothing asks this alone.
func (c *windowsConfigurator) DefaultRoute(context.Context, Family) (Route, error) {
	return Route{}, fmt.Errorf("netcfg: the default route on windows: %w", errors.ErrUnsupported)
}

// Survey's Held are the foreign routes that take their destination ahead of ours
// to it, or could: Windows takes the lowest metric, the interface's included,
// and doesn't say which of two equal ones it takes.
func (c *windowsConfigurator) Survey(ctx context.Context) (Survey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lock == nil {
		return Survey{}, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return Survey{}, err
	}
	v, err := c.view()
	if err != nil {
		return Survey{}, err
	}
	var s Survey
	for _, l := range v.ifcs {
		s.Links = append(s.Links, Link{Name: l.name, Up: l.up})
	}
	uplinks := map[Family]int{}
	for _, f := range []Family{IPv4, IPv6} {
		if r, index, err := v.uplink(f); err == nil {
			s.Defaults, uplinks[f] = append(s.Defaults, r), index
		}
	}
	tun, err := v.ifc(func(i winIfc) bool { return i.ours })
	hasTUN := err == nil
	for _, r := range v.routes {
		l, err := v.byIndex(r.index)
		f := FamilyOf(r.dst.Addr())
		// IPv6 link-local is each link's own: the TUN has the same route, and a
		// program names the link it means.
		if err != nil || !l.connected || l.loopback || l.ours || c.ownRoute(v, r) || r.dst.Addr().IsMulticast() ||
			f == IPv6 && r.dst.Addr().IsLinkLocalUnicast() {
			continue
		}
		if r.dst.Bits() == 0 {
			if r.gw.IsUnspecified() && l.index != uplinks[f] {
				s.FullTunnels = append(s.FullTunnels, l.name)
			}
			continue
		}
		if r.dst.Bits() == 1 {
			s.FullTunnels = append(s.FullTunnels, l.name)
		}
		if hasTUN && winMetric(r.metric, l.metric(f)) <= uint64(tun.metric(f)) {
			s.Held = append(s.Held, r.dst)
		}
		if r.system && r.gw.IsUnspecified() {
			s.OnLink = append(s.OnLink, r.dst)
		} else {
			s.Routes = append(s.Routes, winRouteOf(r, l))
		}
	}
	for _, ps := range []*[]netip.Prefix{&s.Held, &s.OnLink} {
		slices.SortFunc(*ps, comparePrefixes)
		*ps = slices.Compact(*ps)
	}
	slices.SortFunc(s.Routes, func(a, b Route) int {
		return cmp.Or(comparePrefixes(a.Dst, b.Dst), cmp.Compare(a.String(), b.String()))
	})
	slices.Sort(s.FullTunnels)
	s.FullTunnels = slices.Compact(s.FullTunnels)
	return s, nil
}

func winMetric(route, ifc uint32) uint64 { return min(uint64(route)+uint64(ifc), math.MaxUint32) }

func (c *windowsConfigurator) Watch(ctx context.Context) (<-chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lock == nil {
		return nil, ErrClosed
	}
	ch, err := c.k.watch(ctx, &c.events)
	if err != nil {
		return nil, fmt.Errorf("netcfg: watch routes: %w", err)
	}
	return ch, nil
}

var _ EventCounter = (*windowsConfigurator)(nil)

func (c *windowsConfigurator) WatchEvents() WatchEvents { return c.events.events() }

func (c *windowsConfigurator) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lock == nil {
		return nil
	}
	defer func() {
		_ = c.lock.Close()
		c.lock = nil
	}()
	v, err := c.view()
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range v.routes {
		if c.ownRoute(v, r) {
			errs = append(errs, c.delRoute(r, nil))
		}
	}
	ops := winLinks{k: c.k, v: v}
	errs = append(errs, c.adopt(ops))
	return errors.Join(append(errs, c.links.closeAll(ops)...)...)
}

// winLinks answers from the view one Apply or Close took.
type winLinks struct {
	k winKernel
	v winView
}

func (l winIfc) state() linkState {
	return linkState{name: l.name, index: l.index, mtu: l.mtu, up: l.up}
}

func (o winLinks) linkByName(name string) (linkState, error) {
	l, err := o.v.byName(name)
	if err == nil && !l.ours {
		err = fmt.Errorf("netcfg: %s is not thinkpol's adapter: %w", name, ErrConflict)
	}
	return l.state(), err
}

func (o winLinks) linkByIndex(index int) (linkState, error) {
	l, err := o.v.byIndex(index)
	return l.state(), err
}

// setMTU has nothing to put back where the families differed before.
func (o winLinks) setMTU(l linkState, mtu int) error {
	if mtu == 0 {
		return nil
	}
	return o.k.setMTU(l.index, mtu)
}

func (o winLinks) setUp(l linkState, up bool) error {
	return fmt.Errorf("the adapter %s is disabled, enable it (Enable-NetAdapter): %w", l.name, errors.ErrUnsupported)
}

func (o winLinks) addrs(index int) ([]netip.Prefix, error) { return o.k.addrs(index) }

func (o winLinks) addAddr(index int, p netip.Prefix) error { return o.k.addAddr(index, p) }

func (o winLinks) delAddr(index int, p netip.Prefix) error { return o.k.delAddr(index, p) }

// ipMTU is an interface's one MTU from the two families' (0: a family it hasn't
// got). Below IPv6's least, IPv6 keeps the one it had.
func ipMTU(v4, v6 uint32) int {
	if v6 == 0 || v4 < minIPv6MTU || v4 == v6 {
		return int(v4)
	}
	return 0
}
