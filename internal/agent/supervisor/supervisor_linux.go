//go:build linux && !android

package supervisor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/egress"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const selfExe = "/proc/self/exe"

// Supervisor runs one worker per space. Its methods are safe for concurrent use,
// but SetListeners has one caller at a time.
type Supervisor struct {
	opts    Options
	log     *slog.Logger
	cgroups *cgroupParent // nil when cgroup v2 isn't usable (rlimits only)
	iso     isolator
	// root is held for the supervisor's life: one supervisor per node
	// (netcfg.ErrBusy for a second).
	root       netcfg.Configurator
	shared     *shared
	forwarding rootForwarding

	setMu sync.Mutex // one SetSpaces (or Close teardown) at a time

	mu      sync.Mutex
	workers map[netmap.SpaceID]*worker
	slots   map[int]bool
	closed  bool
	// programs are by transport, each with the programChanges it came with.
	programs       map[string]programState
	programChanges uint64
	waysOut
	// routeErr is why the members' traffic isn't routed to exit.
	routeErr error
	// maxFlows caps each space's flows through the root (0: none).
	maxFlows  int
	stopWatch context.CancelFunc
	watchDone chan struct{}
}

// waysOut are the node's interfaces to the internet. Either is empty when there is none
// (its error).
type waysOut struct {
	// uplink is what the spaces' dials leave by.
	uplink    egress.Uplink
	uplinkErr error
	// exit is what their members leave by: Options.EgressInterface, or uplink.
	exit    egress.Interface
	exitErr error
}

// New starts a supervisor with no spaces. It takes the node's supervisor role and
// removes what a dead predecessor left.
func New(opts Options) (*Supervisor, error) {
	opts, err := opts.withDefaults()
	if err != nil {
		return nil, err
	}
	if len(opts.Command) == 0 {
		// The running binary itself, even once an update replaced the file: a
		// worker is always the supervisor's own build.
		opts.Command = []string{selfExe, "worker"}
	}
	if opts.NewRoot == nil {
		return nil, errors.New("supervisor: no NewRoot")
	}
	newIsolator, err := isolatorFor(opts)
	if err != nil {
		return nil, fmt.Errorf("supervisor: %w", err)
	}
	root, err := opts.NewRoot()
	if err != nil {
		return nil, fmt.Errorf("supervisor: %w", err)
	}
	s := &Supervisor{
		opts: opts, log: opts.Log, root: root,
		shared:  newShared(opts.Transports, opts.FairShare, opts.Log, opts.now),
		workers: map[netmap.SpaceID]*worker{}, slots: map[int]bool{}, programs: map[string]programState{},
		forwarding: rootForwarding{sys: opts.sysctls},
		maxFlows:   maxFlows(opts.MaxFlowsPerSpace, opts.sysctls),
		watchDone:  make(chan struct{}),
	}
	s.shared.answerTimeout = opts.StopTimeout
	s.iso = newIsolator(s)
	if err := s.iso.start(); err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("supervisor: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.stopWatch = cancel
	go s.watchWaysOut(ctx)
	return s, nil
}

// removeStaleLinks deletes veths named like a space's: only a dead supervisor can have
// left them, since the caller holds the node's supervisor role.
func removeStaleLinks(log *slog.Logger) ([]string, error) {
	links, err := linkList()
	if err != nil {
		return nil, fmt.Errorf("list links: %w", err)
	}
	var removed []string
	for _, l := range links {
		if !strings.HasPrefix(l.Attrs().Name, LinkPrefix) {
			continue
		}
		log.Warn("removing a dead supervisor's leftover link", "link", l.Attrs().Name)
		if err := netlink.LinkDel(l); err != nil && !errors.Is(err, unix.ENODEV) {
			return removed, fmt.Errorf("remove stale %s: %w", l.Attrs().Name, err)
		}
		removed = append(removed, l.Attrs().Name)
	}
	return removed, nil
}

// linkList lists again when a change raced the dump, as when a dead supervisor's veths
// are still going away with their namespaces.
func linkList() ([]netlink.Link, error) {
	for range 10 {
		links, err := netlink.LinkList()
		if !errors.Is(err, netlink.ErrDumpInterrupted) {
			return links, err
		}
	}
	return nil, fmt.Errorf("links kept changing: %w", netlink.ErrDumpInterrupted)
}

// SetSpaces makes the supervisor serve exactly spaces. It waits for the workers of
// spaces no longer listed to stop; a space already served keeps its worker, which is
// sent the new configuration.
func (s *Supervisor) SetSpaces(spaces []Space) error {
	want, err := validateSpaces(spaces)
	if err != nil {
		return err
	}
	s.setMu.Lock()
	defer s.setMu.Unlock()
	stopping, err := s.leaveSpaces(want)
	if err != nil {
		return err
	}
	s.stopAll(stopping)
	before, was, started, err := s.updateWorkers(spaces)
	if err != nil {
		return err
	}
	// The tables are rebuilt before any new worker's veth carries a packet. On
	// failure the new workers are rolled back (none has a goroutine yet, so a
	// later Close must not wait on them), and what the tables are built from is
	// put back to what they still enforce, so the next SetSpaces sees the
	// difference and applies it.
	err = s.applyTables(before)
	// A running worker gets its config only now, so what it dials leaves the way the
	// config says.
	s.mu.Lock()
	for _, sp := range spaces {
		if w := s.workers[sp.ID]; w != nil {
			w.setConfig(sp.Config, sp.Seeds)
		}
	}
	s.mu.Unlock()
	if err != nil {
		s.rollback(started)
		s.restoreEgress(was)
		return err
	}
	for _, w := range started {
		go s.supervise(w)
	}
	return nil
}

// leaveSpaces changes the credential tables before the caller stops the workers it
// returns: a space leaving is unreachable before its worker stops.
func (s *Supervisor) leaveSpaces(want map[netmap.SpaceID]Space) ([]*worker, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("supervisor: closed")
	}
	if err := s.iso.checkSpaces(want); err != nil {
		return nil, err
	}
	inbound := make(map[transport.SpaceID]map[string][]transport.PeerLink, len(want))
	for id, sp := range want {
		inbound[transport.SpaceID(id)] = sp.Inbound
	}
	for _, id := range s.shared.setSpaces(inbound) {
		if w := s.workers[netmap.SpaceID(id)]; w != nil {
			w.signal(w.listenersChanged)
		}
	}
	var stopping []*worker
	for id, w := range s.workers {
		if _, ok := want[id]; !ok {
			stopping = append(stopping, w)
			delete(s.workers, id)
		}
	}
	return stopping, nil
}

// updateWorkers creates the new spaces' workers without supervising them (started). It
// returns what each running space's table forwarded before, and the egress state to
// put back if the tables can't follow.
func (s *Supervisor) updateWorkers(spaces []Space) (before map[*worker]spaceEgress, was egressBeforeRebuild, started []*worker, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, was, nil, errors.New("supervisor: closed")
	}
	before = s.spaceEgresses()
	was = s.saveEgress()
	s.refreshUplinkLocked()
	for _, sp := range spaces {
		if w, ok := s.workers[sp.ID]; ok {
			w.inbound = sp.Inbound
			w.setEgress(sp.Egress, sp.Dials)
			continue
		}
		slot := 0
		for s.slots[slot] {
			slot++
		}
		s.slots[slot] = true
		w := s.newWorker(sp, slot)
		s.workers[sp.ID] = w
		started = append(started, w)
	}
	return before, was, started, nil
}

func validateSpaces(spaces []Space) (map[netmap.SpaceID]Space, error) {
	want := make(map[netmap.SpaceID]Space, len(spaces))
	for _, sp := range spaces {
		if sp.ID.IsZero() {
			return nil, errors.New("supervisor: zero space id")
		}
		for _, d := range sp.Dials {
			if !d.Address.IsValid() || d.Address.Port() == 0 || d.Address.Addr().Zone() != "" || (d.Network != "udp" && d.Network != "tcp") {
				return nil, fmt.Errorf("supervisor: space %s: dial %v over %q", sp.ID, d.Address, d.Network)
			}
		}
		if _, dup := want[sp.ID]; dup {
			return nil, fmt.Errorf("supervisor: space %s listed twice", sp.ID)
		}
		want[sp.ID] = sp
	}
	return want, nil
}

// applyTables: the caller holds setMu.
func (s *Supervisor) applyTables(before map[*worker]spaceEgress) error {
	if err := s.iso.apply(before); err != nil {
		return err
	}
	s.routeExit()
	return nil
}

// forwardingWanted counts dials too: they leave whatever the egress.
func forwardingWanted(st tableState) [2]bool {
	var want [2]bool
	for _, r := range st.rules {
		want[0], want[1] = want[0] || r.egress[0], want[1] || r.egress[1]
		for _, d := range r.dials {
			if d.wayOut(st.uplink, st.exit) == "" {
				continue
			}
			if d.Address.Addr().Unmap().Is4() {
				want[0] = true
			} else {
				want[1] = true
			}
		}
	}
	return want
}

// spaceEgresses is what each worker's namespace table should forward; the
// caller holds s.mu.
func (s *Supervisor) spaceEgresses() map[*worker]spaceEgress {
	out := make(map[*worker]spaceEgress, len(s.workers))
	for _, w := range s.workers {
		out[w] = s.spaceEgress(w)
	}
	return out
}

// spaceEgress is what w's namespace table should forward; the caller holds
// s.mu.
func (s *Supervisor) spaceEgress(w *worker) spaceEgress {
	grant, dials := w.egressRules()
	if s.opts.EgressInterface == "" {
		dials = nil
	}
	dials = slices.DeleteFunc(dials, func(d Dial) bool { return d.ByExitInterface })
	return spaceEgress{on: s.refuses() && (grant.IPv4 || grant.IPv6), family: s.effective(grant), dials: dials}
}

// refuses says whether a family granted that exit doesn't carry gets ICMP "no route"
// rather than silence; the caller holds s.mu.
func (s *Supervisor) refuses() bool {
	return s.exit.Name != "" || s.opts.EgressInterface != ""
}

func (s *Supervisor) currentSpaceEgress(w *worker) spaceEgress {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spaceEgress(w)
}

func (s *Supervisor) refreshUplink() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshUplinkLocked()
}

// refreshUplinkLocked reports whether what the tables name changed; the caller holds
// s.mu.
func (s *Supervisor) refreshUplinkLocked() bool {
	was := s.waysOut
	s.uplink, s.uplinkErr = s.opts.Uplink()
	if s.uplinkErr = cmp.Or(s.uplinkErr, checkLinkName(s.uplink.Name)); s.uplinkErr != nil {
		s.uplink = egress.Uplink{}
	}
	changed := s.uplink != was.uplink
	if changed {
		s.log.Info("uplink", "uplink", s.uplink.Name, "ipv4", s.uplink.IPv4, "ipv6", s.uplink.IPv6, "err", s.uplinkErr)
	}
	name := s.opts.EgressInterface
	if name == "" {
		s.exit, s.exitErr = egress.Interface{Uplink: s.uplink}, s.uplinkErr
		return changed
	}
	if s.exitErr = checkLinkName(name); s.exitErr == nil {
		s.exit, s.exitErr = egress.FindInterface(name)
	}
	exitChanged := s.exit.Uplink != was.exit.Uplink
	switch {
	case s.exitErr != nil && egressError(s.exitErr) != egressError(was.exitErr):
		s.log.Warn("the egress interface can't be used: the members have no internet", "interface", name, "err", s.exitErr)
	case exitChanged:
		s.log.Info("egress interface", "interface", name, "ipv4", s.exit.IPv4, "ipv6", s.exit.IPv6)
	}
	return changed || exitChanged
}

// checkLinkName refuses a name the tables couldn't match exactly.
func checkLinkName(name string) error {
	if name == "" || len(name) >= unix.IFNAMSIZ || strings.ContainsAny(name, "\x00/ ") || strings.HasPrefix(name, LinkPrefix) {
		return fmt.Errorf("uplink %q: %w", name, errUplinkUnusable)
	}
	return nil
}

// watchWaysOut finds the ways out again when the default route moves (DHCP, a new
// interface) or, with an egress interface, any interface or address changes.
func (s *Supervisor) watchWaysOut(ctx context.Context) {
	defer close(s.watchDone)
	changes, err := netcfg.WatchNetlink(ctx, netns.None(), s.movesWaysOut,
		unix.RTNLGRP_IPV4_ROUTE, unix.RTNLGRP_IPV6_ROUTE, unix.RTNLGRP_LINK, unix.RTNLGRP_IPV4_IFADDR, unix.RTNLGRP_IPV6_IFADDR,
		unix.RTNLGRP_IPV4_RULE, unix.RTNLGRP_IPV6_RULE)
	if err != nil {
		s.log.Warn("not following route changes: the uplink is found again only with SetSpaces", "err", err)
		return
	}
	// What changed since New looked.
	s.uplinkMoved()
	for range changes {
		// Let a burst of changes settle.
		time.Sleep(200 * time.Millisecond)
		select {
		case <-changes:
		default:
		}
		s.uplinkMoved()
	}
	if ctx.Err() == nil {
		s.log.Warn("the route watcher failed: the uplink is found again only with SetSpaces")
	}
}

// movesWaysOut: nil stands for messages the kernel dropped. A rename comes as a link
// message like any other, without the old name.
func (s *Supervisor) movesWaysOut(m *syscall.NetlinkMessage) bool {
	if m == nil {
		return true
	}
	switch m.Header.Type {
	case unix.RTM_NEWROUTE, unix.RTM_DELROUTE:
		return len(m.Data) >= unix.SizeofRtMsg && nl.DeserializeRtMsg(m.Data).Dst_len == 0
	case unix.RTM_NEWLINK, unix.RTM_DELLINK, unix.RTM_NEWADDR, unix.RTM_DELADDR, unix.RTM_DELRULE:
		return s.opts.EgressInterface != ""
	}
	return false
}

func (s *Supervisor) uplinkMoved() {
	s.setMu.Lock()
	defer s.setMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	before := s.spaceEgresses()
	was := s.saveEgress()
	changed := s.refreshUplinkLocked()
	s.mu.Unlock()
	if !changed {
		// The interface may have gone and come back since, without its routes.
		s.routeExit()
		return
	}
	if err := s.applyTables(before); err != nil {
		s.log.Error("the uplink changed, and the tables couldn't follow", "err", err)
		s.restoreEgress(was)
	}
}

func (s *Supervisor) Egress() EgressInfo {
	s.mu.Lock()
	up, err := s.exit.Uplink, cmp.Or(s.exitErr, s.routeErr)
	s.mu.Unlock()
	if err != nil {
		up = egress.Uplink{}
	}
	on := s.forwarding.on()
	return EgressInfo{Interface: s.opts.EgressInterface, Uplink: up.Name, IPv4: up.IPv4, IPv6: up.IPv6, Forwarding4: on[0], Forwarding6: on[1], Err: egressError(err)}
}

type egressBeforeRebuild struct {
	waysOut
	workers map[*worker]workerEgress
}

type workerEgress struct {
	grant EgressGrant
	dials []Dial
}

// saveEgress: the caller holds s.mu.
func (s *Supervisor) saveEgress() egressBeforeRebuild {
	in := egressBeforeRebuild{waysOut: s.waysOut, workers: make(map[*worker]workerEgress, len(s.workers))}
	for _, w := range s.workers {
		grant, dials := w.egressRules()
		in.workers[w] = workerEgress{grant: grant, dials: dials}
	}
	return in
}

// restoreEgress puts back, after a failed rebuild, what the tables are built from to
// what they still enforce. Only that: a config and seeds pushed meanwhile stay, since
// sendSeeds never sends a seed twice to one process, and so do the inbound
// credentials. A worker that restarted meanwhile wired its namespace's table for what
// is being undone: its run loop rewrites it.
func (s *Supervisor) restoreEgress(in egressBeforeRebuild) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wired := s.spaceEgresses()
	s.waysOut = in.waysOut
	for w, e := range in.workers {
		w.setEgress(e.grant, e.dials)
	}
	for w, e := range wired {
		if !s.spaceEgress(w).same(e) {
			w.signal(w.egressChanged)
		}
	}
}

// rollback drops workers that were never supervised: their done channel would never
// close.
func (s *Supervisor) rollback(ws []*worker) {
	s.mu.Lock()
	for _, w := range ws {
		delete(s.workers, w.space)
		delete(s.slots, w.slot)
	}
	inbound := make(map[transport.SpaceID]map[string][]transport.PeerLink, len(s.workers))
	for id, w := range s.workers {
		inbound[transport.SpaceID(id)] = w.inbound
	}
	changed := s.shared.setSpaces(inbound)
	for _, id := range changed {
		if w := s.workers[netmap.SpaceID(id)]; w != nil {
			w.signal(w.listenersChanged)
		}
	}
	s.mu.Unlock()
	for _, w := range ws {
		close(w.done)
		if w.cg != nil {
			if err := w.cg.remove(); err != nil {
				s.log.Warn("removing a rolled-back worker's cgroup", "space", w.space.String(), "err", err)
			}
		}
	}
}

func (s *Supervisor) stopAll(ws []*worker) {
	for _, w := range ws {
		w.cancel()
	}
	for _, w := range ws {
		<-w.done
		// The slot is reused later: none of what it held may carry over.
		s.iso.release(w)
		s.mu.Lock()
		delete(s.slots, w.slot)
		s.mu.Unlock()
		if w.cg != nil {
			if err := w.cg.remove(); err != nil {
				s.log.Warn("removing a worker's cgroup", "space", w.space.String(), "err", err)
			}
		}
	}
}

// SetListeners makes the node listen on exactly ls. A listener that can't be opened is
// reported and the others are served. It returns once its new listeners serve
// ("Shared listeners" in the package doc). One caller at a time: a listener opened by
// a call still waiting is served by that call.
func (s *Supervisor) SetListeners(ls []Listener) error {
	var refused []error
	ls = slices.DeleteFunc(slices.Clone(ls), func(l Listener) bool {
		ap, err := netip.ParseAddrPort(l.Address)
		if err == nil && ap.Port() >= MasqueradePorts[0] && ap.Port() <= MasqueradePorts[1] {
			refused = append(refused, fmt.Errorf("supervisor: listener %s: port inside the masquerade range %d-%d", l.Address, MasqueradePorts[0], MasqueradePorts[1]))
			return true
		}
		return false
	})
	opened, changed, err := s.shared.openListeners(context.Background(), ls)
	err = errors.Join(append(refused, err)...)
	if changed {
		s.mu.Lock()
		for _, w := range s.workers {
			w.signal(w.listenersChanged)
		}
		s.mu.Unlock()
	}
	s.shared.serveOpened(opened)
	return err
}

func (s *Supervisor) Listeners() []ListenerInfo { return s.shared.infos() }

func (s *Supervisor) Workers() []WorkerInfo {
	s.mu.Lock()
	ws := make([]*worker, 0, len(s.workers))
	for _, w := range s.workers {
		ws = append(ws, w)
	}
	s.mu.Unlock()
	slices.SortFunc(ws, func(a, b *worker) int { return a.slot - b.slot })
	out := make([]WorkerInfo, len(ws))
	for i, w := range ws {
		out[i] = w.info()
		out[i].Shared = s.shared.counters(transport.SpaceID(w.space))
	}
	return out
}

// Output is what a space's worker processes wrote, newest last; nil for a space not
// served.
func (s *Supervisor) Output(space netmap.SpaceID) []string {
	s.mu.Lock()
	w := s.workers[space]
	s.mu.Unlock()
	if w == nil {
		return nil
	}
	return w.output.Lines()
}

// Close stops every worker, removes what the supervisor set up and gives up the node's
// supervisor role.
func (s *Supervisor) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	s.shared.close()
	s.stopWatch()
	<-s.watchDone

	s.setMu.Lock() // wait for an in-flight SetSpaces, so nothing is half-started
	defer s.setMu.Unlock()

	s.mu.Lock()
	ws := make([]*worker, 0, len(s.workers))
	for _, w := range s.workers {
		ws = append(ws, w)
	}
	clear(s.workers)
	s.mu.Unlock()

	s.stopAll(ws)
	var errs []error
	if err := s.iso.close(); err != nil {
		errs = append(errs, err)
	}
	if err := s.root.Close(); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("supervisor: close: %w", err)
	}
	return nil
}

// putBackForwarding turns forwarding off before it removes the isolation tables, or the
// root would forward everything for a moment. A family whose forwarding can't be
// turned off keeps the tables, which forward only the spaces' traffic, and its
// record, so the next supervisor tries again.
func (s *Supervisor) putBackForwarding() error {
	err := s.forwarding.restore()
	if on := s.forwarding.owned(); on != [2]bool{} {
		return errors.Join(err, fmt.Errorf("forwarding still on (IPv4, IPv6: %v): the isolation tables stay", on))
	}
	return errors.Join(err, s.clearIsolation())
}

// clearIsolation leaves the tables for no space where an egress interface is named:
// sites go on sending to the flows that were open, and the kernel would answer them by
// the uplink (addExitGuard). The next start or ClearLeftovers takes the tables away.
func (s *Supervisor) clearIsolation() error {
	if s.opts.EgressInterface == "" {
		return removeIsolation()
	}
	return buildIsolation(tableState{exitInterface: s.opts.EgressInterface, transit4: s.opts.TransitIPv4, transit6: s.opts.TransitIPv6})
}
