//go:build linux && !android

package netcfg

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
)

// RouteProtocol is the rtnetlink protocol number on every route the owner's
// configurators add: 84 overlay, 85 supervisor, 86 route-table, all unassigned
// in iproute2's rt_protos. It tells their routes apart, also after a crash.
func (o Owner) RouteProtocol() netlink.RouteProtocol { return netlink.RouteProtocol(83 + int(o)) }

func (o Owner) valid() bool { return o >= OwnerOverlay && o <= OwnerRouteTable }

func isOwnerProtocol(p netlink.RouteProtocol) bool {
	_, ok := ownerOf(p)
	return ok
}

// LockDir's lock files are empty and outlive their configurators harmlessly.
const LockDir = "/run/thinkpol/netcfg"

// The kernel stores IPv6 routes added with metric 0 under this metric.
const ipv6DefaultMetric = 1024

// New works in the calling thread's network namespace.
func New(owner Owner) (Configurator, error) {
	// The namespace handle and the netlink socket must come from one thread's
	// namespace.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ns, err := currentNamespace()
	if err != nil {
		return nil, fmt.Errorf("netcfg: current namespace: %w", err)
	}
	return newLinux(ns, "the current namespace", true, owner)
}

// currentNamespace asks a socket for its namespace when there is no /proc (a
// sandboxed server worker has none); SIOCGSKNS needs CAP_NET_ADMIN there.
func currentNamespace() (netns.NsHandle, error) {
	ns, err := netns.Get()
	if err == nil {
		return ns, nil
	}
	sock, serr := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if serr != nil {
		return netns.None(), errors.Join(err, serr)
	}
	defer func() { _ = unix.Close(sock) }()
	fd, ierr := unix.IoctlRetInt(sock, unix.SIOCGSKNS)
	if ierr != nil {
		return netns.None(), errors.Join(err, fmt.Errorf("SIOCGSKNS: %w", ierr))
	}
	unix.CloseOnExec(fd)
	return netns.NsHandle(fd), nil
}

// NewInNamespace takes a path like /run/netns/<name> or /proc/<pid>/ns/net,
// and doesn't enter the namespace.
func NewInNamespace(path string, owner Owner) (Configurator, error) {
	ns, err := netns.GetFromPath(path)
	if err != nil {
		return nil, fmt.Errorf("netcfg: namespace %s: %w", path, err)
	}
	return newLinux(ns, path, false, owner)
}

// newLinux: current says ns is the calling thread's. Its sockets are then
// opened without switching namespaces, since netlink's switch needs /proc to
// find its way back. They stay in ns whatever thread uses them later.
func newLinux(ns netns.NsHandle, name string, current bool, owner Owner) (Configurator, error) {
	defer func() { _ = ns.Close() }()
	if !owner.valid() {
		return nil, fmt.Errorf("netcfg: unknown owner %v", owner)
	}
	// Watch subscribes in the namespace later, from any thread.
	watchNS, err := unix.FcntlInt(uintptr(ns), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("netcfg: namespace of %s: %w", name, err)
	}
	lock, err := lockOwner(ns, owner)
	if err != nil {
		_ = unix.Close(watchNS)
		return nil, fmt.Errorf("netcfg: %v in %s: %w", owner, name, err)
	}
	at := ns
	if current {
		at = netns.None()
	}
	h, err := netlink.NewHandleAt(at, unix.NETLINK_ROUTE)
	if err != nil {
		_ = unix.Close(lock)
		_ = unix.Close(watchNS)
		return nil, fmt.Errorf("netcfg: netlink in %s: %w", name, err)
	}
	rules, err := newRuleSocket(at)
	if err != nil {
		h.Close()
		_ = unix.Close(lock)
		_ = unix.Close(watchNS)
		return nil, fmt.Errorf("netcfg: rule socket in %s: %w", name, err)
	}
	return &linuxConfigurator{
		h:           h,
		rules:       rules,
		ns:          netns.NsHandle(watchNS),
		lock:        lock,
		proto:       owner.RouteProtocol(),
		closeDump:   dumpRulesOnce,
		closeRoutes: (*linuxConfigurator).ownKernelRoutes,
		closeLinks:  (*linuxConfigurator).newNetlinkOps,
		links:       newLedger(),
	}, nil
}

// lockOwner tells namespaces apart by their nsfs inode, the same for every
// path to one.
func lockOwner(ns netns.NsHandle, owner Owner) (int, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(ns), &st); err != nil {
		return -1, err
	}
	if err := os.MkdirAll(LockDir, 0o700); err != nil {
		return -1, err
	}
	path := filepath.Join(LockDir, fmt.Sprintf("%d-%d.%s.lock", st.Dev, st.Ino, owner))
	// O_NOFOLLOW: in container mode another user (the worker) may create files
	// in LockDir, a symlink among them.
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return -1, err
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return -1, ErrBusy
		}
		return -1, err
	}
	return fd, nil
}

type linuxConfigurator struct {
	mu sync.Mutex
	h  *netlink.Handle
	// rules is the socket for rule dumps and requests; mu serialises its use.
	rules  *nl.SocketHandle
	ns     netns.NsHandle // for Watch
	lock   int
	proto  netlink.RouteProtocol
	closed bool
	// protoKept: added rules have come back with proto, so this kernel keeps
	// rule protocols.
	protoKept bool
	// closeDump, closeRoutes and closeLinks are fields so a test can make a
	// step of Close fail.
	closeDump   func(*nl.SocketHandle, int) ([]rawRule, error)
	closeRoutes func(*linuxConfigurator) (map[routeKey]netlink.Route, error)
	closeLinks  func(*linuxConfigurator) (*netlinkOps, error)

	// Every route with proto is ours, so routes need no records.
	links  ledger
	events watchTally
}

type routeKey struct {
	table  int
	metric int
	dst    netip.Prefix
}

func keyOf(r Route) routeKey {
	return routeKey{table: kernelTable(r.Table), metric: kernelMetric(r), dst: r.Dst}
}

func kernelTable(t int) int {
	if t == 0 {
		return unix.RT_TABLE_MAIN
	}
	return t
}

func kernelMetric(r Route) int {
	if r.Metric == 0 && r.Family() == IPv6 {
		return ipv6DefaultMetric
	}
	return r.Metric
}

func (c *linuxConfigurator) Apply(ctx context.Context, cfg Config) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrClosed
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	keys := make(map[routeKey]Route, len(cfg.Routes))
	for _, r := range cfg.Routes {
		if r.Scope != "" {
			return fmt.Errorf("netcfg: route %v: scoped routes on linux: %w", r, errors.ErrUnsupported)
		}
		if prev, dup := keys[keyOf(r)]; dup {
			return fmt.Errorf("netcfg: routes %v and %v are the same route in the kernel", prev, r)
		}
		keys[keyOf(r)] = r
	}
	var undo undoLog
	if err := c.apply(ctx, cfg, &undo); err != nil {
		if uerr := undo.run(); uerr != nil {
			return fmt.Errorf("%w; undoing it also failed: %w", err, uerr)
		}
		return err
	}
	return nil
}

func (c *linuxConfigurator) apply(ctx context.Context, cfg Config, u *undoLog) error {
	kroutes, err := c.ownKernelRoutes()
	if err != nil {
		return err
	}
	krules, err := c.ownKernelRules()
	if err != nil {
		return err
	}
	ops, err := c.newNetlinkOps()
	if err != nil {
		return err
	}
	want, err := c.links.configure(ctx, ops, cfg.Interfaces, u)
	if err != nil {
		return err
	}
	if err := c.reconcileRoutes(ctx, ops, cfg.Routes, kroutes, u); err != nil {
		return err
	}
	// Rules go in after the routes they lead to, and leave before.
	if err := c.reconcileRules(ctx, cfg.Rules, krules, u); err != nil {
		return err
	}
	return c.links.release(ops, want, u)
}

func (c *linuxConfigurator) reconcileRoutes(ctx context.Context, ops *netlinkOps, routes []Route, kroutes map[routeKey]netlink.Route, u *undoLog) error {
	wantRoutes := make(map[routeKey]bool)
	for _, r := range routes {
		if err := ctx.Err(); err != nil {
			return err
		}
		idx := 0
		if r.Interface != "" {
			l, err := ops.link(r.Interface)
			if err != nil {
				return fmt.Errorf("netcfg: route %v: %w", r, err)
			}
			idx = l.Attrs().Index
		}
		k := keyOf(r)
		wantRoutes[k] = true
		nr := c.toNetlinkRoute(r, idx)
		if kr, ours := kroutes[k]; ours {
			if sameRoute(kr, nr) {
				continue
			}
			if err := c.delKernelRoute(k, kr, u); err != nil {
				return err
			}
		}
		if err := c.addKernelRoute(r, nr, u); err != nil {
			return err
		}
	}
	// Dropped from the config, or a dead predecessor's leftovers.
	for k, kr := range kroutes {
		if wantRoutes[k] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := c.delKernelRoute(k, kr, u); err != nil {
			return err
		}
	}
	return nil
}

// newNetlinkOps dumps the addresses once, so every decision is made against
// that dump.
func (c *linuxConfigurator) newNetlinkOps() (*netlinkOps, error) {
	kaddrs, err := c.kernelAddrs()
	if err != nil {
		return nil, err
	}
	return &netlinkOps{h: c.h, kaddrs: kaddrs, byName: make(map[string]netlink.Link)}, nil
}

type netlinkOps struct {
	h      *netlink.Handle
	kaddrs map[int][]netip.Prefix // by interface index
	byName map[string]netlink.Link
}

func (o *netlinkOps) link(name string) (netlink.Link, error) {
	if l, ok := o.byName[name]; ok {
		return l, nil
	}
	l, err := o.h.LinkByName(name)
	if err != nil {
		return nil, fmt.Errorf("netcfg: interface %s: %w", name, err)
	}
	o.byName[name] = l
	return l, nil
}

func stateOf(l netlink.Link) linkState {
	a := l.Attrs()
	return linkState{name: a.Name, index: a.Index, mtu: a.MTU, up: a.Flags&net.FlagUp != 0}
}

func (o *netlinkOps) linkByName(name string) (linkState, error) {
	l, err := o.link(name)
	if err != nil {
		return linkState{}, err
	}
	return stateOf(l), nil
}

func (o *netlinkOps) linkByIndex(index int) (linkState, error) {
	l, err := o.h.LinkByIndex(index)
	if err != nil {
		return linkState{}, err
	}
	return stateOf(l), nil
}

func (o *netlinkOps) setMTU(l linkState, mtu int) error {
	return o.h.LinkSetMTU(linkAt(l.index), mtu)
}

func (o *netlinkOps) setUp(l linkState, up bool) error {
	if up {
		return o.h.LinkSetUp(linkAt(l.index))
	}
	return o.h.LinkSetDown(linkAt(l.index))
}

func (o *netlinkOps) addrs(index int) ([]netip.Prefix, error) { return o.kaddrs[index], nil }

func (o *netlinkOps) addAddr(index int, p netip.Prefix) error {
	return o.h.AddrAdd(linkAt(index), toNetlinkAddr(p))
}

func (o *netlinkOps) delAddr(index int, p netip.Prefix) error {
	return o.h.AddrDel(linkAt(index), toNetlinkAddr(p))
}

// addKernelRoute adds with EXCL: ours were in the dump, so an existing route
// with the same identity is someone else's.
func (c *linuxConfigurator) addKernelRoute(r Route, nr netlink.Route, u *undoLog) error {
	if err := c.h.RouteAdd(&nr); err != nil {
		if exists(err) {
			return fmt.Errorf("%w: route %v: another owner's or a foreign route has the same destination and metric", ErrConflict, r)
		}
		return fmt.Errorf("netcfg: add route %v: %w", r, err)
	}
	u.push(func() error {
		if err := c.h.RouteDel(&nr); err != nil && !gone(err) {
			return fmt.Errorf("netcfg: remove route %v: %w", r, err)
		}
		return nil
	})
	return nil
}

// delKernelRoute deletes exactly the kernel's entry, so no other route can
// match.
func (c *linuxConfigurator) delKernelRoute(k routeKey, kr netlink.Route, u *undoLog) error {
	del := exactRoute(k, kr)
	err := c.h.RouteDel(&del)
	if gone(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("netcfg: remove route %v: %w", del.Dst, err)
	}
	u.push(func() error { return c.h.RouteAdd(&del) })
	return nil
}

// ownKernelRoutes dumps every table once per Apply or Close, so a reconcile is
// O(routes).
func (c *linuxConfigurator) ownKernelRoutes() (map[routeKey]netlink.Route, error) {
	out := make(map[routeKey]netlink.Route)
	for _, fam := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		routes, err := listRoutes(c.h, fam, &netlink.Route{Table: unix.RT_TABLE_UNSPEC, Protocol: c.proto},
			netlink.RT_FILTER_TABLE|netlink.RT_FILTER_PROTOCOL)
		if err != nil {
			return nil, err
		}
		for _, r := range routes {
			out[routeKey{table: r.Table, metric: r.Priority, dst: dstOf(r, fam)}] = r
		}
	}
	return out, nil
}

func (c *linuxConfigurator) kernelAddrs() (map[int][]netip.Prefix, error) {
	var err error
	for range dumpRetries {
		var addrs []netlink.Addr
		addrs, err = c.h.AddrList(nil, netlink.FAMILY_ALL)
		if errors.Is(err, netlink.ErrDumpInterrupted) {
			continue
		}
		if err != nil {
			break
		}
		out := make(map[int][]netip.Prefix)
		for _, a := range addrs {
			ip, ok := netip.AddrFromSlice(a.IP)
			if !ok {
				continue
			}
			if ip.Is4In6() {
				ip = ip.Unmap()
			}
			ones, _ := a.Mask.Size()
			out[a.LinkIndex] = append(out[a.LinkIndex], netip.PrefixFrom(ip, ones))
		}
		return out, nil
	}
	return nil, fmt.Errorf("netcfg: list addresses: %w", err)
}

func (c *linuxConfigurator) DefaultRoute(ctx context.Context, f Family) (Route, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return Route{}, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return Route{}, err
	}
	ways, err := mainWays(c.h, f)
	if err != nil {
		return Route{}, err
	}
	ways = slices.DeleteFunc(ways, func(w wayOut) bool { return w.Dst.Bits() != 0 })
	if len(ways) == 0 {
		return Route{}, fmt.Errorf("%w (%v)", ErrNoDefaultRoute, f)
	}
	r := slices.MinFunc(ways, func(a, b wayOut) int { return cmp.Compare(a.metric, b.metric) }).Route
	if !r.Gateway.IsValid() && r.Interface == "" {
		return Route{}, fmt.Errorf("netcfg: the %v default route has neither a gateway nor an interface (a nexthop object?)", f)
	}
	return r, nil
}

// PhysicalRoute is main's route to an address by the physical network, another VPN's
// default route only where there is no other, and its interface's index.
func PhysicalRoute(to netip.Addr) (Route, int, error) {
	h, err := netlink.NewHandle(unix.NETLINK_ROUTE)
	if err != nil {
		return Route{}, 0, fmt.Errorf("netcfg: %w", err)
	}
	defer h.Close()
	var ways []wayOut
	for _, f := range []Family{IPv4, IPv6} {
		of, err := mainWays(h, f)
		if err != nil {
			return Route{}, 0, err
		}
		ways = append(ways, of...)
	}
	return wayTo(to, physicalWays(ways))
}

// mainWays are main's usable routes that no owner added.
func mainWays(h *netlink.Handle, f Family) ([]wayOut, error) {
	links, err := h.LinkList()
	if err != nil {
		return nil, fmt.Errorf("netcfg: list interfaces: %w", err)
	}
	byIndex := map[int]*netlink.LinkAttrs{}
	for _, l := range links {
		byIndex[l.Attrs().Index] = l.Attrs()
	}
	fam := netlink.FAMILY_V4
	if f == IPv6 {
		fam = netlink.FAMILY_V6
	}
	routes, err := listRoutes(h, fam, &netlink.Route{Table: unix.RT_TABLE_MAIN}, netlink.RT_FILTER_TABLE)
	if err != nil {
		return nil, err
	}
	const unusable = unix.RTNH_F_DEAD | unix.RTNH_F_LINKDOWN
	var out []wayOut
	for _, r := range routes {
		if isOwnerProtocol(r.Protocol) || r.Type != unix.RTN_UNICAST || r.Flags&unusable != 0 {
			continue
		}
		gw, index := r.Gw, r.LinkIndex
		if len(r.MultiPath) > 0 {
			i := slices.IndexFunc(r.MultiPath, func(nh *netlink.NexthopInfo) bool { return nh.Flags&unusable == 0 })
			if i < 0 {
				continue
			}
			gw, index = r.MultiPath[i].Gw, r.MultiPath[i].LinkIndex
		}
		w := wayOut{Route: Route{Dst: dstOf(r, fam), Metric: r.Priority}, index: index, metric: uint64(r.Priority)}
		if a, ok := netip.AddrFromSlice(gw); ok {
			if f == IPv4 {
				a = a.Unmap()
			}
			w.Gateway = a
		}
		if l := byIndex[index]; l != nil {
			w.Interface, w.tunnel = l.Name, l.Flags&net.FlagPointToPoint != 0
		}
		out = append(out, w)
	}
	return out, nil
}

func (c *linuxConfigurator) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.h == nil {
		return nil
	}
	c.closed = true
	err := c.removeOwned()
	// Whatever happens, the owner's place is freed. Rules and routes left
	// carry the owner's protocol, so its next configurator removes them;
	// addresses and interface changes left are forgotten, and stay until the
	// interface goes.
	c.h.Close()
	c.h = nil
	c.rules.Close()
	_ = c.ns.Close()
	if lerr := unix.Close(c.lock); err == nil {
		err = lerr
	}
	return err
}

// removeOwned goes on past every failure: each kind stands alone, so one that
// can't be listed skips nothing else.
func (c *linuxConfigurator) removeOwned() error {
	var errs []error
	// Rules leave before the routes they lead to.
	dumpOwn := func() ([]rawRule, error) { return c.own(dumpFamilies(c.rules, c.closeDump)) }
	if err := removeOwnRules(dumpOwn, func(kr rawRule) error { return c.delKernelRule(kr, nil) }); err != nil {
		errs = append(errs, err)
	}
	if kroutes, err := c.closeRoutes(c); err != nil {
		errs = append(errs, err)
	} else {
		for k, kr := range kroutes {
			if err := c.delKernelRoute(k, kr, nil); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if ops, err := c.closeLinks(c); err != nil {
		errs = append(errs, err)
	} else {
		errs = append(errs, c.links.closeAll(ops)...)
	}
	return errors.Join(errs...)
}

// dumpRetries bounds the dumps taken when the kernel interrupts one, and those
// dumpRules takes to find two in a row that agree.
const dumpRetries = 5

func listRoutes(h *netlink.Handle, fam int, filter *netlink.Route, mask uint64) ([]netlink.Route, error) {
	var err error
	for range dumpRetries {
		var routes []netlink.Route
		routes, err = h.RouteListFiltered(fam, filter, mask)
		if err == nil {
			return routes, nil
		}
		if !errors.Is(err, netlink.ErrDumpInterrupted) {
			break
		}
	}
	return nil, fmt.Errorf("netcfg: list routes: %w", err)
}

// gone means the thing to remove or restore no longer exists. ENXIO is an IPv6
// address on an interface the kernel has turned IPv6 off on (an MTU below 1280
// does that, taking the addresses along).
func gone(err error) bool {
	var nf netlink.LinkNotFoundError
	return errors.As(err, &nf) || errors.Is(err, errNoInterface) ||
		errors.Is(err, unix.ESRCH) || errors.Is(err, unix.ENOENT) ||
		errors.Is(err, unix.ENODEV) || errors.Is(err, unix.EADDRNOTAVAIL) ||
		errors.Is(err, unix.ENXIO)
}

func exists(err error) bool { return errors.Is(err, unix.EEXIST) }

func linkAt(index int) netlink.Link {
	return &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: index}}
}

func ipNet(p netip.Prefix) *net.IPNet {
	return &net.IPNet{IP: p.Addr().AsSlice(), Mask: net.CIDRMask(p.Bits(), p.Addr().BitLen())}
}

func toNetlinkAddr(p netip.Prefix) *netlink.Addr {
	a := &netlink.Addr{IPNet: ipNet(p)}
	if p.Addr().Is6() {
		// Usable at once: no duplicate address detection on an overlay.
		a.Flags = unix.IFA_F_NODAD
	}
	return a
}

func (c *linuxConfigurator) toNetlinkRoute(r Route, linkIndex int) netlink.Route {
	nr := netlink.Route{
		Dst:       ipNet(r.Dst),
		LinkIndex: linkIndex,
		Table:     kernelTable(r.Table),
		Priority:  kernelMetric(r),
		Protocol:  c.proto,
		Type:      unix.RTN_UNICAST,
	}
	switch r.Type {
	case RouteThrow:
		nr.Type = unix.RTN_THROW
	case RouteUnreachable:
		nr.Type = unix.RTN_UNREACHABLE
	}
	if nr.Type != unix.RTN_UNICAST {
		return nr
	}
	if r.Gateway.IsValid() {
		nr.Gw = r.Gateway.AsSlice()
	} else if r.Family() == IPv4 {
		nr.Scope = netlink.SCOPE_LINK
	}
	return nr
}

// exactRoute keeps the kernel's scope: netlink sends the route's own, not
// "any", in a delete.
func exactRoute(k routeKey, kr netlink.Route) netlink.Route {
	return netlink.Route{
		Dst:       ipNet(k.dst),
		Gw:        kr.Gw,
		LinkIndex: kr.LinkIndex,
		Scope:     kr.Scope,
		Table:     k.table,
		Priority:  kr.Priority,
		Protocol:  kr.Protocol,
		Type:      kr.Type,
	}
}

func sameRoute(kr, nr netlink.Route) bool {
	if kr.Type != nr.Type {
		return false
	}
	if nr.Type != unix.RTN_UNICAST {
		return true // a throw or unreachable route is its key and type
	}
	return len(kr.MultiPath) == 0 && kr.Gw.Equal(nr.Gw) && kr.Scope == nr.Scope &&
		(nr.LinkIndex == 0 || kr.LinkIndex == nr.LinkIndex) && kr.Type == unix.RTN_UNICAST
}

// dstOf allows for the kernel leaving out a default route's destination.
func dstOf(r netlink.Route, fam int) netip.Prefix {
	if r.Dst == nil {
		if fam == netlink.FAMILY_V6 {
			return netip.PrefixFrom(netip.IPv6Unspecified(), 0)
		}
		return netip.PrefixFrom(netip.IPv4Unspecified(), 0)
	}
	a, ok := netip.AddrFromSlice(r.Dst.IP)
	if !ok {
		return netip.Prefix{}
	}
	if fam == netlink.FAMILY_V4 {
		a = a.Unmap()
	}
	ones, _ := r.Dst.Mask.Size()
	return netip.PrefixFrom(a, ones)
}
