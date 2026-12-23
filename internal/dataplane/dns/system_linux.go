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

// Whenever systemd-resolved runs, the TUN becomes its link for every name;
// unless /etc/resolv.conf sends everything to resolved's stub, it is rewritten
// too. A Supplemental configuration is resolved's alone.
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

func rewritesResolvConf(c SystemConfig, stub, resolved bool) bool {
	return !c.Supplemental && (!stub || !resolved)
}

// RestoreSystem puts back a resolv.conf the node left managed (it crashed,
// or the machine went down while it ran). Call it when the node starts.
func RestoreSystem() error { return restoreResolvConf(etcResolvConf) }

// SystemUpstreams leaves out exclude (the node's own) and resolved's stub.
func SystemUpstreams(exclude []netip.Addr) ([]netip.Addr, error) {
	return upstreamsFrom(etcResolvConf, resolvedUplink, exclude)
}

func usesResolvedStub() bool {
	content, err := originalResolvConf(etcResolvConf)
	return err == nil && onlyStubs(nameservers(content))
}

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

type resolved struct {
	conn  *dbus.Conn
	index int32
	// uplink: resolved is the OS's resolver (resolv.conf names its stub),
	// so its servers are the OS's own.
	uplink bool
	// A field so tests can point it at a temporary file.
	uplinkFile string
	// linkName is "" for a link it can't name. A field for tests.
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

// cfg is set already: the read at setup filters by cfg.Servers and tells
// cfg.Upstreams.
func newResolved(conn *dbus.Conn, index int32, c SystemConfig, uplink bool, uplinkFile string) *resolved {
	return &resolved{conn: conn, index: index, uplink: uplink, uplinkFile: uplinkFile, linkName: interfaceName,
		cfg: c, stop: make(chan struct{}), stopped: make(chan struct{}), untold: uplink && startsUntold(c)}
}

// Update turns off what resolved would add on its own (LLMNR, mDNS,
// DNS-over-TLS, DNSSEC checks): the node's resolver doesn't answer it.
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

// A Supplemental configuration has no problem: the other links' domains are
// meant to keep their names. r.mu is held.
func (r *resolved) problemNow() error {
	if r.cfg.Supplemental {
		return nil
	}
	return r.check()
}

// The routing-only domain "." ("~.") takes every name.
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
	for _, d := range c.Routed {
		domains = append(domains, resolvedDomain{d, true})
	}
	return domains, true
}

func (r *resolved) call(method string, args ...any) error {
	return r.conn.Object(resolvedName, resolvedPath).Call(resolvedManager+"."+method, 0, append([]any{r.index}, args...)...).Err
}

// check finds what can take names past the link: a domain with servers on any
// other link, or globally. resolved sends a name to the links whose domain
// matches it best, all of them on a tie: another link's domain beats "~." for
// the names under it, and another "~." (which NetworkManager adds to the
// connection with the default route) shares every name. Links without domains
// get names only when no domain matches, which "~." rules out.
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

// Index 0 is global.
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

func interfaceName(index int32) string {
	ifc, err := net.InterfaceByIndex(int(index))
	if err != nil {
		return ""
	}
	return ifc.Name
}

// Called with r.mu held, only when uplink.
func (r *resolved) read() (ups []netip.Addr, ok bool) {
	b, err := readUplink(r.uplinkFile)
	if err != nil {
		return nil, false
	}
	ups, uerr := upstreamsFromContent(b, r.uplinkFile, r.cfg.Servers)
	return ups, uerr == nil
}

// firstRead returns what to run after unlocking, or nil. r.mu is held.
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

// apply returns what to run after unlocking, or nil. r.mu is held.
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
	changed := !slices.Equal(ups, r.servers)
	firstGoodRead := r.untold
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

// resolved also drops the link's configuration when the TUN goes away.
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
