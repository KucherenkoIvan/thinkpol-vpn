package agent

import (
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// Status is a node's state as the local API reports it. It holds no public address,
// key or secret and nothing quoted from the map (PRD S1, S4): nodes are the
// space's opaque ids, addresses are the overlay's, and whatever failed is named
// from fixed vocabularies.
type Status struct {
	Mode       Mode
	Space      netmap.SpaceID
	MapVersion uint64
	// MapsRefused counts maps that were invalid, or not for this node, since it
	// started; one merely not newer isn't counted.
	MapsRefused uint64
	Removed     bool
	// ModeMismatch: the map makes a node run in device mode a server; it runs
	// nothing of the map, as while removed.
	ModeMismatch bool
	Connection   Connection
	// Retrying: a start, an Apply or (on a server) serving the map failed and
	// waits to be retried.
	Retrying bool
	// DataPlane is a device's, nil while its data plane is down.
	DataPlane *dataplane.Status
	// Listeners counts a device's.
	Listeners int
	// Interface is a device's TUN while its data plane runs.
	Interface       string
	Workers         []WorkerStatus
	PublicListeners []PublicListenerStatus
	Egress          *supervisor.EgressInfo
	// RulePreset is a device's stored preset; while the data plane switches,
	// the new one as soon as the router enforces it. RulesEnforced: the
	// router enforces it. PresetUnavailable: the map can't build it, so it is
	// enforced failing closed. RulesIncomplete: the router enforces it, but
	// laying out the rest failed and is retried.
	RulePreset        string
	RulesEnforced     bool
	PresetUnavailable bool
	RulesIncomplete   bool
	ConnectOnBoot     bool
	KillSwitch        KillSwitchStatus
	// RouteScope is empty on a server.
	RouteScope routetable.RouteScope
	// LastRunCrashed: the previous run under a device's service left a trace on
	// its stderr; Diagnostics has it.
	LastRunCrashed bool
	// LastRunUnreadable: the crash trace file was there but wasn't read;
	// Diagnostics says why.
	LastRunUnreadable bool
	// DNSUnprotected: a connected device's OS may resolve names outside the
	// node's resolver (pointing it failed, or another link's domains in
	// systemd-resolved), so names may leave outside the tunnel.
	DNSUnprotected bool
	// DNSCauses are for people, and name no server address, only a service or
	// link and match domains.
	DNSCauses []string
	// DNSUpstreamsStale: the last read of the OS's own resolvers failed, so
	// the direct upstreams are the ones read before and `direct` names may not
	// resolve. The OS still resolves through the node: on its own it is not
	// DNSUnprotected.
	DNSUpstreamsStale bool
	// DNSNoUpstream: a connected device's resolver has no direct upstream to
	// ask, or the OS names none now (its previous ones are still asked):
	// `direct` names may not resolve. Not set with DNSUpstreamsStale: those
	// upstreams are unknown, not absent.
	DNSNoUpstream bool
	// DNSUpstreamsRefused is an exit's: how many of the resolver's upstreams
	// the worker's egress refuses (each is logged with its address).
	DNSUpstreamsRefused int
	// ExitsUnanswered counts a connected device's exits that have left a
	// WireGuard handshake unanswered past the deadline while their first hop
	// was up (exitHandshakes): traffic sent through them is lost.
	// DefaultExitUnanswered: one of them carries an address family's
	// background route, so that family's destinations no other route names are
	// lost.
	ExitsUnanswered       int
	DefaultExitUnanswered bool
}

type Connection uint8

const (
	// A device whose data plane is down on purpose, or a node that isn't
	// running.
	Disconnected Connection = iota
	// A device meant to be connected whose data plane isn't up, or a running
	// server that serves none of its map's listeners.
	Connecting
	Connected
	// A running server whose first serve of its map has ended with at least
	// one listener serving, or with none listed. A listener serves once each
	// space's worker knows it, or after the supervisor's StopTimeout.
	Serving
)

func (c Connection) String() string {
	switch c {
	case Disconnected:
		return "disconnected"
	case Connecting:
		return "connecting"
	case Connected:
		return "connected"
	case Serving:
		return "serving"
	}
	return "unknown"
}

type WorkerStatus struct {
	Space  netmap.SpaceID
	Ready  bool
	Starts int
	// RestartAt is when a restart after a crash is due.
	ReadySince, RestartAt time.Time
	// LastExit is a code; the supervisor's log has the detail.
	LastExit supervisor.ExitReason
}

// PublicListenerStatus leaves out the listener's address.
type PublicListenerStatus struct {
	Transport                        string
	Routed, Unauthenticated, NoSpace uint64
	StreamsOverloaded                uint64
	// StreamsBoundClosed counts connections the transport closed past its
	// own bounds.
	StreamsBoundClosed uint64
	// Rejected counts the peer links the transport refused to route.
	Rejected int
}

var ErrServerMode = errors.New("agent: a server node always serves its spaces")

// ErrDNSUnprotected: the device is up, but its OS may resolve names outside the
// tunnel (Status.DNSUnprotected).
var ErrDNSUnprotected = errors.New("agent: connected, but the system may resolve names outside the tunnel")

// ErrNotRunning: a kill switch toggle or rule preset is still stored for the
// node's next start.
var ErrNotRunning = errors.New("agent: the node is not running")

// StartError is a data plane that failed to start. Step is safe to show anyone; Err
// is the detail, for the node's own log.
type StartError struct {
	Step dataplane.Step
	Err  error
}

const (
	StepTUN    dataplane.Step = "tun" // creating the TUN or taking the overlay's network configuration
	StepEngine dataplane.Step = "engine"
)

func (e *StartError) Error() string { return e.Err.Error() }
func (e *StartError) Unwrap() error { return e.Err }

// report keeps a node's status: written by the goroutines that run the node, read
// from any.
type report struct {
	mu          sync.Mutex
	mode        Mode
	space       netmap.SpaceID
	version     uint64
	mapsRefused uint64
	removed     bool
	mismatch    bool
	conn        connState
	retrying    bool
	// serverRunning: a server's map loop runs. serving is set once each serve
	// of a map has ended.
	serverRunning, serving bool
	// engine is cleared before the engine closes, and Status calls it under
	// mu, so it is never used closed.
	engine        *dataplane.Engine
	listeners     int
	workers       workerReporter
	preset        string
	connectOnBoot bool
	// switching is the preset the data plane is laying out ("" when none);
	// layoutFailed is about preset.
	switching    string
	layoutFailed bool
	killSwitch   KillSwitchStatus
	routeScope   routetable.RouteScope
	lastRun      LastRun
	// dns says why a device's OS may resolve outside its resolver.
	dns func() error
	// dnsNoUpstream is nil while no resolver runs.
	dnsNoUpstream       func() bool
	dnsUpstreamsRefused int
	exitDeadline        time.Duration
}

type workerReporter interface {
	Workers() []supervisor.WorkerInfo
	Listeners() []supervisor.ListenerInfo
	Egress() supervisor.EgressInfo
}

func (p *report) set(f func(p *report)) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	f(p)
}

func (p *report) status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.statusLocked()
}

// forDiagnostics takes the status, the TUN's name ("" while down) and the last Apply
// (nil before one) together.
func (p *report) forDiagnostics() (Status, string, *dataplane.ApplyTrace) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.engine == nil {
		return p.statusLocked(), "", nil
	}
	st, tr, ok := p.engine.StatusAndLastApply()
	var last *dataplane.ApplyTrace
	if ok {
		last = &tr
	}
	return p.statusWith(&st), p.engine.TUNName(), last
}

func (p *report) lastRunTrace() LastRun {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastRun
}

func (p *report) statusLocked() Status { return p.statusWith(nil) }

// statusWith takes the engine's status if it was read already (nil: read it now).
func (p *report) statusWith(dp *dataplane.Status) Status {
	s := Status{Mode: p.mode, Space: p.space, MapVersion: p.version, MapsRefused: p.mapsRefused, Removed: p.removed, ModeMismatch: p.mismatch, Retrying: p.retrying, Listeners: p.listeners, DNSUpstreamsRefused: p.dnsUpstreamsRefused,
		LastRunCrashed: p.lastRun.Crashed(), LastRunUnreadable: p.lastRun.Unreadable != ""}
	if p.mode != ModeServer {
		s.RulePreset, s.ConnectOnBoot = p.preset, p.connectOnBoot
		s.KillSwitch, s.RouteScope = p.killSwitch, p.routeScope
	}
	switch {
	case p.mode == ModeServer && !p.serverRunning:
		s.Connection = Disconnected
	case p.mode == ModeServer && p.serving:
		s.Connection = Serving
	case p.mode == ModeServer:
		s.Connection = Connecting
	case p.conn == connConnected:
		s.Connection = Connected
	case p.conn != connDisconnected:
		s.Connection = Connecting
	}
	if p.engine != nil {
		if dp == nil {
			st := p.engine.Status()
			dp = &st
		}
		st := *dp
		s.DataPlane, s.Interface = &st, p.engine.TUNName()
		// The router may still enforce the previous preset: Status shows
		// the stored one, enforced only once the router is on it. A switch
		// whose router took the new preset shows it while the OS routing
		// table catches up; choosing the stored preset again is no switch, so
		// its failed layout stays shown.
		routed := st.Rules.Preset.String()
		switched := p.switching != "" && p.switching != p.preset && routed == p.switching
		if switched {
			s.RulePreset = routed
		}
		s.RulesEnforced = s.RulePreset == routed
		s.PresetUnavailable = s.RulesEnforced && st.Rules.PresetUnavailable
		// A switch the router took is being laid out: an earlier
		// preset's failed layout isn't its.
		s.RulesIncomplete = s.RulesEnforced && p.layoutFailed && !switched
		var problem error
		if p.dns != nil {
			problem = p.dns()
		}
		s.DNSUnprotected = dns.Unprotected(problem)
		s.DNSCauses = dns.Causes(problem)
		s.DNSUpstreamsStale = errors.Is(problem, dns.ErrUpstreamsStale)
		// Unknown upstreams (stale) aren't absent ones: one cause, one code.
		s.DNSNoUpstream = !s.DNSUpstreamsStale &&
			(errors.Is(problem, dns.ErrNoSystemUpstream) || p.dnsNoUpstream != nil && p.dnsNoUpstream())
		s.ExitsUnanswered, s.DefaultExitUnanswered = exitHandshakes(&st, p.exitDeadline)
	}
	if p.workers != nil {
		for _, w := range p.workers.Workers() {
			s.Workers = append(s.Workers, WorkerStatus{
				Space: w.Space, Ready: w.Ready, Starts: w.Starts, ReadySince: w.ReadyAt, RestartAt: w.NextStart,
				LastExit: w.LastExitReason,
			})
		}
		e := p.workers.Egress()
		s.Egress = &e
		for _, l := range p.workers.Listeners() {
			s.PublicListeners = append(s.PublicListeners, PublicListenerStatus{
				Transport: l.Transport, Routed: l.Routed, Unauthenticated: l.Unauthenticated, NoSpace: l.NoSpace,
				StreamsOverloaded: l.StreamsOverloaded, StreamsBoundClosed: l.StreamsBoundClosed, Rejected: len(l.Rejected),
			})
		}
	}
	return s
}

// exitHandshakes counts the unanswered exits. Ages are measured to st.ReadAt, never
// to a later clock reading: a stall before grading would age the snapshot's
// initiations past answers it can't show.
//
// The deadline runs from the first initiation sent since the exit's first hop came
// up: while the hop is down the problem is the neighbor's, and an initiation from
// before says nothing of the exit. An exit sent nothing since isn't counted
// (WireGuard gives up retrying after 90 s without traffic). A chain has one exit,
// so an exit carrying either family's background route unanswered is the internet
// lost, whatever the other exits do.
func exitHandshakes(st *dataplane.Status, deadline time.Duration) (unanswered int, defaultUnanswered bool) {
	up := make(map[netmap.NodeID]bool, len(st.Neighbors))
	for _, n := range st.Neighbors {
		up[netmap.NodeID(n.Node)] = n.Up
	}
	for _, p := range st.Peers {
		sent := p.FirstInitiationSinceLinkUp
		if !p.Exit || !up[p.FirstHop] || sent.IsZero() || st.ReadAt.Sub(sent) < deadline {
			continue
		}
		unanswered++
		defaultUnanswered = defaultUnanswered || slices.Contains(st.Rules.DefaultExits[:], p.ID)
	}
	return unanswered, defaultUnanswered
}

type HealthLevel uint8

const (
	HealthOK HealthLevel = iota
	HealthDegraded
	HealthDown
)

func (l HealthLevel) String() string {
	switch l {
	case HealthOK:
		return "ok"
	case HealthDegraded:
		return "degraded"
	case HealthDown:
		return "down"
	}
	return "unknown"
}

type Health struct {
	Level    HealthLevel
	Problems []Problem
}

type Problem string

const (
	ProblemDisconnected Problem = "disconnected"
	ProblemRemoved      Problem = "removed_from_space"
	// The map makes a node run in device mode a server; it carries nothing
	// until its operator sets server mode.
	ProblemModeMismatch   Problem = "mode_mismatch"
	ProblemStarting       Problem = "starting"
	ProblemRetrying       Problem = "retrying"
	ProblemApplyFailed    Problem = "apply_failed"    // DataPlane.LastApplyError says where
	ProblemNoLinkUp       Problem = "no_link_up"      // no adjacent node answers
	ProblemNeighborDown   Problem = "neighbor_down"   // some adjacent node doesn't answer
	ProblemSkipped        Problem = "entries_skipped" // the map holds entries the node can't use
	ProblemWorkerDown     Problem = "worker_down"     // a space's worker isn't ready
	ProblemWorkerRestarts Problem = "worker_restarted"
	ProblemLinksRejected  Problem = "links_rejected" // a public listener refused peer links
	// The map can't build the device's rule preset, so it is enforced failing
	// closed (no internet but the local ranges' direct routes).
	ProblemPresetUnavailable Problem = "rule_preset_unavailable"
	// Laying out the rule preset failed before the router took it (retried):
	// the router keeps the preset it had.
	ProblemPresetNotEnforced Problem = "rule_preset_not_enforced"
	// The router enforces the rule preset, but laying out the rest failed
	// (retried): a chain's exit without its device drops that chain's
	// traffic.
	ProblemPresetIncomplete Problem = "rule_preset_incomplete"
	// A rule names a chain the device doesn't have, or whose exit it can't use:
	// what the rule matches is blocked.
	ProblemRuleChain Problem = "rule_chain_unavailable"
	// The OS routing table doesn't hold the rules now: traffic may go around
	// the tunnel.
	ProblemRouteTable Problem = "route_table_not_enforced"
	// Other software's policy rules come before the route table's and may
	// route traffic around the tunnel.
	ProblemRulesAhead Problem = "policy_rules_ahead"
	// Other routes the route table can't outrank take overlay addresses (a
	// hostile network's host routes, macOS): those peers' traffic leaves
	// around the tunnel.
	ProblemOverlayRoutesAhead Problem = "overlay_routes_ahead"
	// The leak guard isn't in place (retried): IPv6 from interface-bound
	// sockets may go around the tunnel.
	ProblemGuard Problem = "ipv6_guard_not_enforced"
	// The OS can't hold the leak guard (Linux: no nf_tables; macOS: no
	// `anchor "com.apple/*"` in pf's main ruleset): the device connects, but
	// IPv6 from interface-bound sockets isn't confined.
	ProblemGuardUnsupported Problem = "ipv6_guard_unsupported"
	// The kill switch isn't as meant, or is in place but not whole (on macOS pf
	// skips an interface, which the log names). Retried at the node's next
	// event or tick, a pf skip only after half the re-apply period. While it
	// should be in, traffic may leave around the tunnel when it is down.
	ProblemKillSwitch Problem = "kill_switch_not_enforced"
	// The OS can't hold the kill switch (Linux: no nf_tables; macOS: no
	// pfctl).
	ProblemKillSwitchUnsupported Problem = "kill_switch_unsupported"
	// A route record of thinkpol's was found corrupt this boot (macOS) while
	// routes with thinkpol's route flag that no record names are in place.
	// Those are left alone as foreign ones: a running owner still removes its
	// own and rewrites its record at its next change; the rest stay until
	// reboot unless they went with their owner's interface. A leftover host
	// route sends its address around the tunnel; leftover reject routes keep
	// blocking. Removing a set-aside file acknowledges the problem; it does
	// not remove the routes.
	ProblemRouteRecordsCorrupt Problem = "route_records_corrupt"
	// Names may leave outside the tunnel.
	ProblemDNSUnprotected Problem = "dns_not_protected"
	// The last read of the OS's own resolvers failed, so `direct` names may
	// not resolve; the OS still resolves through the node.
	ProblemDNSUpstreamsStale Problem = "dns_upstreams_stale"
	// The resolver asks the upstreams the worker's egress doesn't refuse; with
	// none left tunnel-bound names fail.
	ProblemDNSUpstreamRefused Problem = "dns_upstream_refused"
	// `direct` names don't resolve.
	ProblemDNSNoUpstream Problem = "dns_no_upstream"
	// An exit has left WireGuard's handshake unanswered past the deadline while
	// its first hop was up (exitHandshakes). Down when it carries either
	// family's background (/0) route, degraded otherwise. The background route
	// is the action with the most addresses, which may not be the default
	// rule's (rules before it can take every address). Only a completed
	// handshake clears it, even if the device goes idle.
	ProblemExitNoHandshake Problem = "exit_no_handshake"
)

func (s Status) Health() Health {
	var h Health
	add := func(level HealthLevel, problem Problem) {
		h.Level = max(h.Level, level)
		h.Problems = append(h.Problems, problem)
	}
	if s.Removed {
		add(HealthDown, ProblemRemoved)
	}
	if s.ModeMismatch {
		add(HealthDown, ProblemModeMismatch)
	}
	switch s.Connection {
	case Disconnected:
		add(HealthDown, ProblemDisconnected)
	case Connecting:
		if s.Retrying {
			add(HealthDown, ProblemRetrying)
		} else if !s.Removed && !s.ModeMismatch {
			add(HealthDown, ProblemStarting)
		}
	case Serving:
		s.serverProblems(add)
	}
	if s.DataPlane != nil {
		s.dataPlaneProblems(add)
	}
	switch s.KillSwitch.Error {
	case "", KillSwitchNotApplied:
	case KillSwitchUnsupported:
		add(HealthDegraded, ProblemKillSwitchUnsupported)
	default:
		add(HealthDegraded, ProblemKillSwitch)
	}
	return h
}

func (s Status) serverProblems(add func(HealthLevel, Problem)) {
	if s.Retrying {
		add(HealthDegraded, ProblemRetrying)
	}
	down, restarted := false, false
	for _, w := range s.Workers {
		down = down || !w.Ready
		restarted = restarted || w.Starts > 1
	}
	if down {
		add(HealthDown, ProblemWorkerDown)
	}
	if restarted {
		add(HealthDegraded, ProblemWorkerRestarts)
	}
	for _, l := range s.PublicListeners {
		if l.Rejected > 0 {
			add(HealthDegraded, ProblemLinksRejected)
			break
		}
	}
	if s.DNSUpstreamsRefused > 0 {
		add(HealthDegraded, ProblemDNSUpstreamRefused)
	}
}

func (s Status) dataPlaneProblems(add func(HealthLevel, Problem)) {
	dp := s.DataPlane
	if dp.LastApplyError != "" {
		add(HealthDegraded, ProblemApplyFailed)
	}
	up := 0
	for _, n := range dp.Neighbors {
		if n.Up {
			up++
		}
	}
	switch {
	case len(dp.Neighbors) > 0 && up == 0:
		add(HealthDown, ProblemNoLinkUp)
	case up < len(dp.Neighbors):
		add(HealthDegraded, ProblemNeighborDown)
	}
	// The node addresses alone route nothing to an exit or by the
	// preset: none of their problems is the device's.
	routesAll := s.RouteScope != routetable.RouteScopeOverlay
	if routesAll {
		s.exitProblems(add)
	}
	if len(dp.Skipped) > 0 {
		add(HealthDegraded, ProblemSkipped)
	}
	if routesAll {
		s.presetProblems(add)
		if slices.ContainsFunc(dp.Rules.Skipped, func(r rules.Skip) bool { return r.Reason == rules.ReasonNoChain }) {
			add(HealthDegraded, ProblemRuleChain)
		}
	}
	routeTableProblems(dp.RouteTable, add)
	if s.DNSUnprotected {
		add(HealthDegraded, ProblemDNSUnprotected)
	}
	if s.DNSUpstreamsStale {
		add(HealthDegraded, ProblemDNSUpstreamsStale)
	}
	if s.DNSNoUpstream {
		add(HealthDegraded, ProblemDNSNoUpstream)
	}
}

func (s Status) exitProblems(add func(HealthLevel, Problem)) {
	switch {
	case s.DefaultExitUnanswered:
		add(HealthDown, ProblemExitNoHandshake)
	case s.ExitsUnanswered > 0:
		add(HealthDegraded, ProblemExitNoHandshake)
	}
}

func (s Status) presetProblems(add func(HealthLevel, Problem)) {
	if s.PresetUnavailable {
		add(HealthDegraded, ProblemPresetUnavailable)
	}
	if !s.RulesEnforced && s.RulePreset != "" {
		add(HealthDegraded, ProblemPresetNotEnforced)
	}
	if s.RulesIncomplete {
		add(HealthDegraded, ProblemPresetIncomplete)
	}
}

func routeTableProblems(rt dataplane.RouteTableStatus, add func(HealthLevel, Problem)) {
	if rt.Error != "" {
		add(HealthDown, ProblemRouteTable)
	} else if rt.Enforced && rt.RulesAhead > 0 {
		add(HealthDegraded, ProblemRulesAhead)
	}
	if rt.Error == "" && rt.OverlayAhead > 0 {
		add(HealthDown, ProblemOverlayRoutesAhead)
	}
	if rt.CorruptRecords > 0 && rt.UnownedRoutes > 0 {
		add(HealthDegraded, ProblemRouteRecordsCorrupt)
	}
	switch rt.GuardError {
	case "":
	case dataplane.RouteTableGuardUnsupported:
		add(HealthDegraded, ProblemGuardUnsupported)
	default:
		add(HealthDegraded, ProblemGuard)
	}
}
