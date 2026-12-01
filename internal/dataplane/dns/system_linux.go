//go:build linux && !android

package dns

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	etcResolvConf = "/etc/resolv.conf"
	// resolvedUplink lists the servers systemd-resolved itself uses.
	resolvedUplink = "/run/systemd/resolve/resolv.conf"
)

// SetSystem points the OS resolver at c.Servers until Restore. Whenever
// systemd-resolved runs, the TUN becomes its link for every name (over
// D-Bus); unless /etc/resolv.conf sends everything to resolved's stub, it
// is rewritten too, and watched, and rewritten again if another program
// replaces it. A Supplemental configuration is resolved's alone: the
// TUN's routing-only domains (none of resolved's default route), and
// resolv.conf left as it is; without resolved there is nothing to set,
// and it says so in c.Log.
func SetSystem(c SystemConfig) (System, error) {
	if len(c.Servers) == 0 {
		return nil, errors.New("dns: no resolver address to point the system at")
	}
	if err := checkSupplemental(c); err != nil {
		return nil, err
	}
	var parts systems
	stub := usesResolvedStub()
	if conn, err := resolvedBus(); err == nil {
		r, err := setResolved(conn, c, stub)
		if err != nil {
			return nil, err
		}
		parts = append(parts, r)
	}
	if c.Supplemental && len(parts) == 0 && c.Log != nil {
		c.Log.Warn("DNS: systemd-resolved isn't running, so the system sends no names to the node: the space's names resolve only by asking its resolver directly", "domains", c.Search)
	}
	if rewritesResolvConf(c, stub, len(parts) > 0) {
		rc, err := setResolvConfTimed(etcResolvConf, resolvedUplink, c, resolvConfTimes)
		if err != nil {
			_ = parts.Restore()
			return nil, err
		}
		parts = append(parts, rc)
	}
	return parts, nil
}

// rewritesResolvConf says whether SetSystem rewrites /etc/resolv.conf:
// unless it sends everything to resolved's stub (stub) and resolved runs,
// and never for a Supplemental configuration, which is resolved's alone.
func rewritesResolvConf(c SystemConfig, stub, resolved bool) bool {
	return !c.Supplemental && (!stub || !resolved)
}

// RestoreSystem puts back a resolv.conf the node left managed (it crashed,
// or the machine went down while it ran). Call it when the node starts.
func RestoreSystem() error { return restoreResolvConf(etcResolvConf) }

// SystemUpstreams are the resolvers the OS uses on its own: the servers
// /etc/resolv.conf named before the node managed it, or, when it names
// systemd-resolved's stub, the servers resolved uses. Addresses in
// exclude (the node's own) and the stub are left out.
func SystemUpstreams(exclude []netip.Addr) ([]netip.Addr, error) {
	return upstreamsFrom(etcResolvConf, resolvedUplink, exclude)
}

func usesResolvedStub() bool {
	content, err := originalResolvConf(etcResolvConf)
	return err == nil && onlyStubs(nameservers(content))
}

// systems is a configuration in several parts, all applied.
type systems []System

func (s systems) Update(c SystemConfig) error {
	var errs []error
	for _, p := range s {
		errs = append(errs, p.Update(c))
	}
	return errors.Join(errs...)
}

func (s systems) Problem() error {
	var errs []error
	for _, p := range s {
		errs = append(errs, p.Problem())
	}
	return errors.Join(errs...)
}

func (s systems) deferred() bool {
	return slices.ContainsFunc(s, Deferred)
}

func (s systems) Restore() error {
	var errs []error
	for _, p := range s {
		errs = append(errs, p.Restore())
	}
	return errors.Join(errs...)
}

const (
	resolvedName    = "org.freedesktop.resolve1"
	resolvedPath    = "/org/freedesktop/resolve1"
	resolvedManager = "org.freedesktop.resolve1.Manager"
	// resolvedCheck is how often resolved's other links are checked.
	resolvedCheck = 5 * time.Second
)

// resolvedBus connects to the system bus if systemd-resolved owns its
// name there.
func resolvedBus() (*dbus.Conn, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	var running bool
	if err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, resolvedName).Store(&running); err != nil || !running {
		_ = conn.Close()
		return nil, errors.New("dns: systemd-resolved is not running")
	}
	return conn, nil
}

// resolved is the overlay link's configuration in systemd-resolved.
type resolved struct {
	conn  *dbus.Conn
	index int32
	// uplink: resolved is the OS's resolver (resolv.conf names its stub),
	// so its servers are the OS's own.
	uplink bool
	// uplinkFile is resolved's uplink resolv.conf (a field so tests can
	// point it at a temporary file).
	uplinkFile string
	// linkName names a link by its index, "" when it can't (a field so
	// tests name links of their own).
	linkName func(index int32) string

	mu      sync.Mutex
	cfg     SystemConfig
	problem error
	servers []netip.Addr // the uplink servers last seen
	// untold: the first good read is still owed (startsUntold).
	untold  bool
	stop    chan struct{}
	stopped chan struct{}
}

type resolvedAddr struct {
	Family  int32
	Address []byte
}

type resolvedDomain struct {
	Domain      string
	RoutingOnly bool
}

type resolvedLinkAddr struct {
	Ifindex int32
	Family  int32
	Address []byte
}

type resolvedLinkDomain struct {
	Ifindex     int32
	Domain      string
	RoutingOnly bool
}

func setResolved(conn *dbus.Conn, c SystemConfig, uplink bool) (*resolved, error) {
	ifc, err := net.InterfaceByName(c.Interface)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	r := newResolved(conn, int32(ifc.Index), c, uplink, resolvedUplink)
	r.mu.Lock()
	tell := r.firstRead()
	r.mu.Unlock()
	if err := r.Update(c); err != nil {
		_ = r.call("RevertLink")
		_ = conn.Close()
		return nil, err
	}
	go r.watch(tell)
	return r, nil
}

// newResolved builds the link's configuration with cfg set: the read at
// setup filters by cfg.Servers and tells cfg.Upstreams.
func newResolved(conn *dbus.Conn, index int32, c SystemConfig, uplink bool, uplinkFile string) *resolved {
	return &resolved{conn: conn, index: index, uplink: uplink, uplinkFile: uplinkFile, linkName: interfaceName,
		cfg: c, stop: make(chan struct{}), stopped: make(chan struct{}), untold: uplink && startsUntold(c)}
}

// Update configures the link: the resolver's addresses, every name
// ("~.") plus the search domains, the default route; nothing resolved
// would add on its own (LLMNR, mDNS, its own DNS-over-TLS or DNSSEC
// checks, which the node's resolver doesn't answer). Supplemental: the
// search domains as routing-only domains, and not the default route.
func (r *resolved) Update(c SystemConfig) error {
	if err := checkSupplemental(c); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = c
	var addrs []resolvedAddr
	for _, a := range c.Servers {
		family := int32(2) // AF_INET
		if a.Is6() {
			family = 10 // AF_INET6
		}
		addrs = append(addrs, resolvedAddr{family, a.AsSlice()})
	}
	domains, defaultRoute := linkDomains(c)
	steps := []struct {
		method string
		arg    any
	}{
		{"SetLinkDNS", addrs},
		{"SetLinkDomains", domains},
		{"SetLinkDefaultRoute", defaultRoute},
		{"SetLinkLLMNR", "no"},
		{"SetLinkMulticastDNS", "no"},
		{"SetLinkDNSOverTLS", "no"},
		{"SetLinkDNSSEC", "no"},
	}
	for _, s := range steps {
		if err := r.call(s.method, s.arg); err != nil {
			return fmt.Errorf("dns: systemd-resolved %s: %w", s.method, err)
		}
	}
	r.problem = r.problemNow()
	return nil
}

// problemNow is check's answer, or nil for a Supplemental configuration:
// the other links' domains are meant to keep their names. Called with
// r.mu held.
func (r *resolved) problemNow() error {
	if r.cfg.Supplemental {
		return nil
	}
	return r.check()
}

// linkDomains are the link's domains in resolved and whether it is
// resolved's default route: every name ("~.") and the search domains, or,
// Supplemental, the search domains alone, routing-only.
func linkDomains(c SystemConfig) ([]resolvedDomain, bool) {
	if c.Supplemental {
		var domains []resolvedDomain
		for _, d := range c.Search {
			domains = append(domains, resolvedDomain{d, true})
		}
		return domains, false
	}
	domains := []resolvedDomain{{".", true}}
	for _, d := range c.Search {
		domains = append(domains, resolvedDomain{d, false})
	}
	return domains, true
}

func (r *resolved) call(method string, args ...any) error {
	return r.conn.Object(resolvedName, resolvedPath).Call(resolvedManager+"."+method, 0, append([]any{r.index}, args...)...).Err
}

// check finds what can take names past the link: a domain configured on
// any other link, or globally, where there are servers to send its names
// to. resolved sends a name to the links whose domain matches it best,
// all of them on a tie: another link's domain beats the link's "~." for
// the names under it, and another "~." (which NetworkManager adds to the
// connection with the default route) shares every name. Links without
// domains get names only when no domain matches, which "~." rules out;
// a domain without servers sends its names nowhere.
func (r *resolved) check() error {
	manager := r.conn.Object(resolvedName, resolvedPath)
	var domains []resolvedLinkDomain
	var servers []resolvedLinkAddr
	for _, p := range []struct {
		name string
		to   any
	}{{"Domains", &domains}, {"DNS", &servers}} {
		v, err := manager.GetProperty(resolvedManager + "." + p.name)
		if err == nil {
			err = v.Store(p.to)
		}
		if err != nil {
			return unprotected("systemd-resolved couldn't be read", fmt.Errorf("reading systemd-resolved's %s: %v", p.name, err))
		}
	}
	return otherLinkDomains(r.index, domains, servers, r.linkName)
}

// otherLinkDomains are the domains on links other than index, or global
// (index 0), that have servers to send their names to: a cause per link,
// named by linkName (its index when that names none).
func otherLinkDomains(index int32, domains []resolvedLinkDomain, servers []resolvedLinkAddr, linkName func(int32) string) error {
	served := map[int32]bool{}
	for _, s := range servers {
		served[s.Ifindex] = true
	}
	byLink := map[int32][]string{}
	var links []int32
	for _, d := range domains {
		if d.Ifindex == index || !served[d.Ifindex] {
			continue
		}
		name := d.Domain
		if d.RoutingOnly {
			name = "~" + name
		}
		if _, seen := byLink[d.Ifindex]; !seen {
			links = append(links, d.Ifindex)
		}
		byLink[d.Ifindex] = append(byLink[d.Ifindex], name)
	}
	slices.Sort(links)
	var errs []error
	for _, l := range links {
		names := byLink[l]
		what := "domain "
		if len(names) > 1 {
			what = "domains "
		}
		what += domainList(names)
		where := "has global " + what
		if l != 0 {
			link := fmt.Sprintf("link %d", l)
			if n := linkName(l); n != "" {
				link = "link " + n
			}
			where = link + " has " + what
		}
		// The cause may cut the list short: the log has all of it.
		errs = append(errs, unprotected("systemd-resolved "+where, fmt.Errorf("link %d: %s", l, strings.Join(names, ", "))))
	}
	return errors.Join(errs...)
}

// interfaceName is the name of the interface at index, "" if none.
func interfaceName(index int32) string {
	ifc, err := net.InterfaceByIndex(int(index))
	if err != nil {
		return ""
	}
	return ifc.Name
}

// read is a read of the uplink file through readUplink: a missing,
// unreadable or empty file is a failed read, not an empty answer.
// Called with r.mu held, only when uplink.
func (r *resolved) read() (ups []netip.Addr, ok bool) {
	b, err := readUplink(r.uplinkFile)
	if err != nil {
		return nil, false
	}
	ups, uerr := upstreamsFromContent(b, r.uplinkFile, r.cfg.Servers)
	return ups, uerr == nil
}

// firstRead is the read at setup: the tell for it, run after unlocking,
// or nil. Called with r.mu held.
func (r *resolved) firstRead() func() {
	if !r.uplink {
		return nil
	}
	ups, ok := r.read()
	if !ok {
		return nil
	}
	r.servers = ups
	if !r.untold {
		return nil
	}
	r.untold = false
	tell := r.cfg.Upstreams
	if tell == nil {
		return nil
	}
	return func() { tell(ups) }
}

// apply is one watch tick's read: what to tell the caller, run after
// unlocking, or nil. Called with r.mu held.
func (r *resolved) apply() func() {
	if !r.uplink {
		return nil
	}
	ups, ok := r.read()
	if !ok {
		// A failed read keeps the previous servers and, while untold,
		// the stale report.
		return nil
	}
	tell := r.cfg.Upstreams
	// After the first good read, a change alone is told.
	changed := !slices.Equal(ups, r.servers)
	firstGoodRead := r.untold
	// A good read clears untold, told or not.
	r.servers, r.untold = ups, false
	if tell == nil || (!firstGoodRead && !changed) {
		return nil
	}
	return func() { tell(ups) }
}

func (r *resolved) watch(first func()) {
	defer close(r.stopped)
	if first != nil {
		first()
	}
	t := time.NewTicker(resolvedCheck)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
		}
		r.mu.Lock()
		r.problem = r.problemNow()
		tell := r.apply()
		r.mu.Unlock()
		if tell != nil {
			tell()
		}
	}
}

func (r *resolved) Problem() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return errors.Join(r.problem, staleUpstreams(r.untold))
}

// Restore reverts the link's configuration (resolved also drops it when
// the TUN goes away).
func (r *resolved) Restore() error {
	select {
	case <-r.stop:
		return nil
	default:
	}
	close(r.stop)
	<-r.stopped
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.call("RevertLink")
	_ = r.conn.Close()
	return err
}
