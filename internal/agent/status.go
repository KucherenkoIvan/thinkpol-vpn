package agent

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Status is a node's state as the local API reports it. It holds no public address,
// key or secret (PRD S1, S4): nodes are the space's opaque ids, with the names the
// node's own section gives them, addresses are the overlay's or local-network's
// private subnets, and whatever
// failed is named from fixed vocabularies.
type Status struct {
	// Isolation is empty for a node that doesn't run closed off.
	Isolation  supervisor.Isolation
	Space      netmap.SpaceID
	MapVersion uint64
	// MapsRefused counts maps that were invalid, or not for this node, since it
	// started; one merely not newer isn't counted.
	MapsRefused uint64
	// NoSpace: the machine is in no space (Newcomer). Joining: it is on the way
	// into one.
	NoSpace, Joining bool
	Removed          bool
	// IsolationMismatch: the map is for a node that runs closed off and this one
	// doesn't, or the reverse; it runs nothing of the map, as while removed.
	IsolationMismatch bool
	// Rejected is what the map asks of the node and its config.json doesn't
	// allow, and the defaults it has for it that the node can't use.
	Rejected []Rejected
	// NoEndpoint: the map gives a node that doesn't run closed off links, and none of them has an endpoint
	// left to dial.
	NoEndpoint bool
	// onlyP2P are the neighbors with no other link: a way that doesn't open is no
	// problem.
	onlyP2P []path.NodeID
	// sleepers are the peers that may sleep. The links to them open with traffic,
	// so the data plane's neighbors have them only while they are up. A node that runs
	// closed off has none.
	sleepers   []path.NodeID
	Connection ConnectionState
	// Retrying: a start, an Apply or (closed off) serving the map failed and
	// waits to be retried.
	Retrying bool
	// DataPlane is the node's own, or what a worker says of its: not to
	// be trusted further than to show it. Nil while the data plane is down, or
	// when the worker gave none (DataPlaneError).
	DataPlane      *dataplane.Status
	DataPlaneError DataPlaneError
	// Listeners counts those outside a worker.
	Listeners int
	// Interface is a device's TUN while its data plane runs.
	Interface       string
	Workers         []WorkerStatus
	PublicListeners []PublicListenerStatus
	Egress          *supervisor.EgressInfo
	// SplitTunnel is the device's choice; while the data plane switches,
	// the new one as soon as the router enforces it. RulesEnforced: the
	// router enforces it. SplitTunnelUnavailable: the map can't build it, so it is
	// enforced failing closed. RulesIncomplete: the router enforces it, but
	// laying out the rest failed and is retried.
	SplitTunnel            string
	RulesEnforced          bool
	SplitTunnelUnavailable bool
	RulesIncomplete        bool
	// Exits are the chains the member may pick from (SetExit), the space's own
	// choice first. Exit is the one in use, to be read as SplitTunnel is.
	Exits []string
	Exit  string
	// EntryNodes are the nodes whose links' transports the member picks, connected or not.
	EntryNodes    []EntryNodeStatus
	ConnectOnBoot bool
	KillSwitch    KillSwitchStatus
	// Mode is empty on a node that runs closed off.
	Mode routetable.Mode
	// AddressRules are the member's own (Node.SetAddressRules), not config.json's.
	AddressRules []netmap.Rule
	// SpaceName is empty where the map gives none.
	SpaceName string
	// LastRunCrashed: the previous run under the service left a trace on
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
	// SpaceNamesUnresolved: in mode lan the OS couldn't be given the node's
	// resolver for the space's names, or ignores it (Windows, under Group
	// Policy's own name rules).
	SpaceNamesUnresolved bool
	// DNSUpstreamsRefused is an exit node's: how many of the resolver's upstreams
	// the worker's egress refuses (each is logged with its address).
	DNSUpstreamsRefused int
	// ExitNodesUnanswered counts a connected device's exit nodes that have left a
	// WireGuard handshake unanswered past the deadline while their first hop
	// was up (exitNodeHandshakes): traffic sent through them is lost.
	// DefaultExitNodeUnanswered: one of them carries an address family's
	// background route, so that family's destinations no other route names are
	// lost.
	ExitNodesUnanswered       int
	DefaultExitNodeUnanswered bool
	Plugins                   []PluginStatus
	// Sources are domain.Settings.Sources, on a node that runs closed off those of its
	// links' settings.
	Sources map[string]domain.Source
}

type EntryNodeStatus struct {
	ID netmap.NodeID
	// Name is the id where the map names none.
	Name string
	// Transports are in the space's order.
	Transports []EntryNodeTransport
	// Choice is the member's as far as it is in force.
	Choice TransportChoice
}

type EntryNodeTransport struct {
	Name         string
	FallbackOnly bool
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
	// SocketDrops is supervisor.ListenerInfo's.
	SocketDrops uint64
	// Refused counts the peer links the transport refused to route.
	Refused int
}

// ErrDNSUnprotected: the device is up, but its OS may resolve names outside the
// tunnel (Status.DNSUnprotected).
var ErrDNSUnprotected = errors.New("agent: connected, but the system may resolve names outside the tunnel")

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
	isolation   supervisor.Isolation
	space       netmap.SpaceID
	version     uint64
	mapsRefused uint64
	removed     bool
	mismatch    bool
	rejected    []Rejected
	noEndpoint  bool
	conn        ConnectionState
	retrying    bool
	// engine is cleared before the engine closes, and Status calls it under
	// mu, so it is never used closed.
	engine        *dataplane.Engine
	listeners     int
	workers       workerReporter
	connectOnBoot bool
	// chosen is the member's choice of rules, and switching the one the data
	// plane is laying out (zero when none); layoutFailed is about chosen.
	chosen, switching ruleChoice
	layoutFailed      bool
	killSwitch        KillSwitchStatus
	mode              routetable.Mode
	addressRules      []netmap.Rule
	sources           map[string]domain.Source
	// section is the last one the node had, and transports are
	// domain.Settings.Transports.
	section    netmap.Section
	transports domain.TransportChoices
	lastRun    LastRun
	// dns says why a device's OS may resolve outside its resolver.
	dns func() error
	// dnsNoUpstream is nil while no resolver runs.
	dnsNoUpstream       func() bool
	dnsUpstreamsRefused int
	exitDeadline        time.Duration
	programs            map[string]PluginStatus
}

type workerReporter interface {
	Workers() []supervisor.WorkerInfo
	Report(netmap.SpaceID) ([]byte, error)
	Listeners() []supervisor.ListenerInfo
	Egress() supervisor.EgressInfo
}

type ruleChoice struct{ splitTunnel, exit string }

func choiceOf(l rules.Local) ruleChoice { return ruleChoice{l.SplitTunnel.String(), l.Exit} }

func routedChoice(st dataplane.RuleStatus) ruleChoice {
	return ruleChoice{st.SplitTunnel.String(), st.Exit}
}

func (p *report) Took(s domain.Settings) {
	p.set(func(p *report) { p.chosen, p.transports, p.switching = choiceOf(s.Rules), s.Transports, ruleChoice{} })
}

func (p *report) Chose(own domain.Choices, s domain.Settings) {
	p.set(func(p *report) {
		p.connectOnBoot, p.mode, p.addressRules, p.sources = s.ConnectOnBoot, routetable.Mode(s.Mode), nil, s.Sources
		if own.AddressRules != nil {
			p.addressRules = *own.AddressRules
		}
		p.killSwitch.On, p.killSwitch.AllowLocalNetwork = s.KillSwitch, s.AllowLocalNetwork
	})
}

func (p *report) MapRefused() { p.set(func(p *report) { p.mapsRefused++ }) }

func (p *report) set(f func(p *report)) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	f(p)
}

// inUse is the section while the node runs it, else empty.
func (p *report) inUse() netmap.Section {
	if p.removed || p.mismatch {
		return netmap.Section{}
	}
	return p.section
}

func (s Status) ClosedOff() bool { return s.Isolation != "" }

func (p *report) closedOff() bool { return p.isolation != "" }

func (p *report) status() Status {
	p.mu.Lock()
	s, workers := p.statusWith(nil), p.workers
	p.mu.Unlock()
	s.askWorker(workers)
	return s
}

// forDiagnostics takes the status, the TUN's name ("" while down) and the last Apply
// (nil before one) together.
func (p *report) forDiagnostics() (Status, string, *dataplane.ApplyTrace) {
	p.mu.Lock()
	var dp *dataplane.Status
	var tun string
	var last *dataplane.ApplyTrace
	if p.engine != nil {
		st, tr, ok := p.engine.StatusAndLastApply()
		dp, tun = &st, p.engine.TUNName()
		if ok {
			last = &tr
		}
	}
	s, workers := p.statusWith(dp), p.workers
	p.mu.Unlock()
	s.askWorker(workers)
	return s, tun, last
}

func (p *report) lastRunTrace() LastRun {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastRun
}

// statusWith takes the engine's status if it was read already (nil: read it now).
func (p *report) statusWith(dp *dataplane.Status) Status {
	s := Status{Isolation: p.isolation, Space: p.space, MapVersion: p.version, MapsRefused: p.mapsRefused, Removed: p.removed, IsolationMismatch: p.mismatch, Rejected: p.rejected, Plugins: p.allPlugins(), NoEndpoint: p.noEndpoint, Retrying: p.retrying, Listeners: p.listeners, DNSUpstreamsRefused: p.dnsUpstreamsRefused,
		LastRunCrashed: p.lastRun.Crashed(), LastRunUnreadable: p.lastRun.Unreadable != "", SpaceName: p.section.SpaceName, onlyP2P: onlyP2PPeers(p.transports.Dialed(p.section).Links)}
	shown, section := p.chosen, p.inUse()
	s.Connection, s.Sources = p.conn, p.sources
	if p.closedOff() {
		s.Sources = maps.Clone(p.sources)
		maps.DeleteFunc(s.Sources, func(key string, _ domain.Source) bool {
			return key != "link_redial_interval_ms" && !strings.HasPrefix(key, "transports.")
		})
	} else {
		s.ConnectOnBoot, s.EntryNodes = p.connectOnBoot, entryNodes(section, p.transports)
		s.KillSwitch, s.Mode, s.AddressRules, s.sleepers = p.killSwitch, p.mode, p.addressRules, sleepers(p.section)
	}
	if p.engine != nil {
		if dp == nil {
			st := p.engine.Status()
			dp = &st
		}
		st := *dp
		s.DataPlane, s.Interface, st.Neighbors = &st, p.engine.TUNName(), withoutAsleep(st.Neighbors, s.sleepers)
		// The router may still enforce the previous one: Status shows
		// the stored one, enforced only once the router is on it. A switch
		// whose router took the new one shows it while the OS routing
		// table catches up; choosing the stored one again is no switch, so
		// its failed layout stays shown.
		routed := routedChoice(st.Rules)
		switched := p.switching != ruleChoice{} && p.switching != p.chosen && routed == p.switching
		if switched {
			shown = routed
		}
		s.RulesEnforced = shown == routed
		s.SplitTunnelUnavailable = s.RulesEnforced && st.Rules.SplitTunnelUnavailable
		// A switch the router took is being laid out: an earlier
		// one's failed layout isn't its.
		s.RulesIncomplete = s.RulesEnforced && p.layoutFailed && !switched
		var problem error
		if p.dns != nil {
			problem = p.dns()
		}
		s.DNSUnprotected = dns.Unprotected(problem)
		s.DNSCauses = dns.Causes(problem)
		s.SpaceNamesUnresolved = errors.Is(problem, dns.ErrNamesUnresolved)
		s.DNSUpstreamsStale = errors.Is(problem, dns.ErrUpstreamsStale)
		// Unknown upstreams (stale) aren't absent ones: one cause, one code.
		s.DNSNoUpstream = !s.DNSUpstreamsStale &&
			(errors.Is(problem, dns.ErrNoSystemUpstream) || p.dnsNoUpstream != nil && p.dnsNoUpstream())
		s.ExitNodesUnanswered, s.DefaultExitNodeUnanswered = exitNodeHandshakes(&st, p.transports.Dialed(p.section).Peers, p.exitDeadline)
	}
	if !p.closedOff() {
		s.SplitTunnel, s.Exits, s.Exit = shown.splitTunnel, section.Presets.Exits, exitOf(section, shown)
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
				StreamsOverloaded: l.StreamsOverloaded, StreamsBoundClosed: l.StreamsBoundClosed,
				SocketDrops: l.SocketDrops, Refused: len(l.Rejected),
			})
		}
	}
	return s
}

// exitOf is the chain the internet's traffic takes with a choice of rules, "" where the
// rules send it around the tunnel or nowhere.
func exitOf(s netmap.Section, c ruleChoice) string {
	space, presets := rules.WithExit(s.Rules, s.Presets, c.exit)
	if c.splitTunnel != rules.SplitTunnelSpace.String() {
		return presets.Chain
	}
	for _, r := range space {
		if r.Match.Kind == netmap.MatchDefault {
			return r.Action.Chain
		}
	}
	return ""
}

func sleepers(s netmap.Section) (out []path.NodeID) {
	for _, p := range s.Peers {
		if p.Sleeps {
			out = append(out, path.NodeID(p.ID))
		}
	}
	return out
}

func withoutAsleep(neighbors []path.NeighborStatus, sleepers []path.NodeID) []path.NeighborStatus {
	return slices.DeleteFunc(slices.Clone(neighbors), func(n path.NeighborStatus) bool {
		return !n.Up && slices.Contains(sleepers, n.Node)
	})
}

func entryNodes(s netmap.Section, choices domain.TransportChoices) []EntryNodeStatus {
	names := map[netmap.NodeID]string{}
	for _, p := range s.Peers {
		names[p.ID] = p.Name
	}
	choices = choices.InForce(s)
	var out []EntryNodeStatus
	for _, l := range domain.EntryLinks(s) {
		r := EntryNodeStatus{ID: l.Peer, Name: cmp.Or(names[l.Peer], l.Peer.String()), Choice: choices[l.Peer]}
		for _, e := range l.Endpoints {
			t := EntryNodeTransport{Name: e.Transport, FallbackOnly: e.FallbackOnly}
			if !slices.Contains(r.Transports, t) {
				r.Transports = append(r.Transports, t)
			}
		}
		out = append(out, r)
	}
	return out
}

// Reach counts a device's entry nodes, the nodes it links to itself that never sleep.
type Reach struct {
	Up, Total int
	// Via names the entry node that carries the background traffic now: the first
	// hop of the exit node that takes it, by id where the map names none. Empty before the first
	// packet, while no path to that exit works, and where that traffic stays
	// outside the tunnel.
	Via string
}

// Reach is nil while a device's data plane is down, and on a server, whose
// neighbors come and go.
func (s Status) Reach() *Reach {
	if s.ClosedOff() || s.DataPlane == nil {
		return nil
	}
	r := &Reach{}
	names := map[netmap.NodeID]string{}
	for _, n := range s.DataPlane.Neighbors {
		if slices.Contains(s.sleepers, n.Node) {
			continue
		}
		r.Total++
		if n.Up {
			r.Up++
		}
	}
	for _, p := range s.DataPlane.Peers {
		names[p.ID] = p.Name
	}
	if s.Mode == routetable.ModeLAN {
		return r
	}
	for _, p := range s.DataPlane.Peers {
		if p.Exit && p.FirstHop != (netmap.NodeID{}) && slices.Contains(s.DataPlane.Rules.DefaultExitNodes[:], p.ID) {
			r.Via = cmp.Or(names[p.FirstHop], p.FirstHop.String())
			break
		}
	}
	return r
}

// exitNodeHandshakes counts the unanswered exit nodes, which one that dialed gives no path is
// from the start. Ages are measured to st.ReadAt, never
// to a later clock reading: a stall before grading would age the snapshot's
// initiations past answers it can't show.
//
// The deadline runs from the first initiation sent since the exit node's first hop came
// up: while the hop is down the problem is the neighbor's, and an initiation from
// before says nothing of the exit. An exit node sent nothing since isn't counted
// (WireGuard gives up retrying after 90 s without traffic). A chain has one exit,
// so an exit node carrying either family's background route unanswered is the internet
// lost, whatever the other exit nodes do.
func exitNodeHandshakes(st *dataplane.Status, dialed []netmap.Peer, deadline time.Duration) (unanswered int, defaultUnanswered bool) {
	for _, p := range st.Peers {
		sent := p.FirstInitiationSinceLinkUp
		noPath := slices.ContainsFunc(dialed, func(d netmap.Peer) bool { return d.ID == p.ID && len(d.Paths) == 0 })
		if !p.Exit || !noPath && (sent.IsZero() || st.ReadAt.Sub(sent) < deadline) {
			continue
		}
		unanswered++
		defaultUnanswered = defaultUnanswered || slices.Contains(st.Rules.DefaultExitNodes[:], p.ID)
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
	// The machine is in no space, or on the way into one.
	ProblemNoSpace Problem = "no_space"
	ProblemJoining Problem = "joining"

	ProblemStopped Problem = "stopped"
	ProblemRemoved Problem = "removed_from_space"
	// The map asks what needs a node that runs closed off of one that doesn't, or
	// the reverse; it carries nothing until its config.json or the map changes.
	ProblemIsolationMismatch Problem = "isolation_mismatch"
	// The map has a link's endpoint or a listener on a transport, or turns
	// a switch on, that config.json doesn't list: it isn't used (Rejected).
	ProblemTransportNotAllowed = Problem(domain.TransportNotAllowed)
	ProblemSwitchNotAllowed    = Problem(domain.SwitchNotAllowed)
	// The map has a default for the node that it can't use (Rejected).
	ProblemDefaultNotUsable = Problem(domain.DefaultNotUsable)

	// A plugin doesn't run (Plugins) and is started again.
	ProblemTransportPluginDown Problem = "transport_plugin_down"

	ProblemStarting       Problem = "starting"
	ProblemRetrying       Problem = "retrying"
	ProblemApplyFailed    Problem = "apply_failed"    // DataPlane.LastApplyError says where
	ProblemNoLinkUp       Problem = "no_link_up"      // no adjacent node answers
	ProblemNeighborDown   Problem = "neighbor_down"   // some adjacent node doesn't answer
	ProblemSkipped        Problem = "entries_skipped" // the map holds entries the node can't use
	ProblemWorkerDown     Problem = "worker_down"     // a space's worker isn't ready
	ProblemWorkerRestarts Problem = "worker_restarted"
	ProblemLinksRefused   Problem = "links_refused" // a public listener refused peer links
	// ProblemEgressInterface: config.json's egress interface is missing, down or
	// not routed to, so the members have no internet, and links by it are down.
	ProblemEgressInterface Problem = "egress_interface_down"
	// The map can't build the device's split tunnel, so it is enforced failing
	// closed (no internet but the local ranges' direct routes).
	ProblemSplitTunnelUnavailable Problem = "split_tunnel_unavailable"
	// Laying out the split tunnel failed before the router took it (retried):
	// the router keeps the one it had.
	ProblemSplitTunnelNotEnforced Problem = "split_tunnel_not_enforced"
	// The router enforces the split tunnel, but laying out the rest failed
	// (retried): a chain's exit without its device drops that chain's
	// traffic.
	ProblemSplitTunnelIncomplete Problem = "split_tunnel_incomplete"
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
	// Most of what the node's resolver asked in the last minute got no answer. The
	// fault may be anyone's: the exit node's, its upstreams', the network's.
	ProblemDNSNoAnswer Problem = "dns_no_answer"
	// The space's names may not resolve on this device; every other name is as
	// without thinkpol.
	ProblemSpaceNames Problem = "space_names_not_resolved"
	// An exit node has left WireGuard's handshake unanswered past the deadline while
	// its first hop was up (exitNodeHandshakes). Down when it carries either
	// family's background (/0) route, degraded otherwise. The background route
	// is the action with the most addresses, which may not be the default
	// rule's (rules before it can take every address). Only a completed
	// handshake clears it, even if the device goes idle.
	ProblemExitNodeNoHandshake Problem = "exit_node_no_handshake"
)

func (s Status) Health() Health {
	var h Health
	add := func(level HealthLevel, problem Problem) {
		h.Level = max(h.Level, level)
		h.Problems = append(h.Problems, problem)
	}
	if s.NoSpace {
		if s.Joining {
			return Health{Level: HealthDown, Problems: []Problem{ProblemJoining}}
		}
		return Health{Level: HealthDown, Problems: []Problem{ProblemNoSpace}}
	}
	if s.Removed {
		add(HealthDown, ProblemRemoved)
	}
	if s.IsolationMismatch {
		add(HealthDown, ProblemIsolationMismatch)
	}
	switch s.Connection {
	case ConnectionStopped:
		add(HealthDown, ProblemStopped)
	case ConnectionStarting:
		add(HealthDown, ProblemStarting)
	case ConnectionRetrying:
		add(HealthDown, ProblemRetrying)
	case ConnectionServing:
		s.serverProblems(add)
	}
	switch {
	case s.DataPlane == nil:
	case !s.ClosedOff():
		s.dataPlaneProblems(add)
	case s.DataPlane.LastApplyError != "":
		// A device that is off is no problem of the server's, so none of the
		// links' are.
		add(HealthDegraded, ProblemApplyFailed)
	}
	if s.DataPlane != nil && s.DataPlane.NamesUnanswered {
		add(HealthDegraded, ProblemDNSNoAnswer)
	}
	switch s.KillSwitch.Error {
	case "", KillSwitchNotApplied:
	case KillSwitchUnsupported:
		add(HealthDegraded, ProblemKillSwitchUnsupported)
	default:
		add(HealthDegraded, ProblemKillSwitch)
	}
	if slices.ContainsFunc(s.Plugins, func(p PluginStatus) bool { return p.Down != "" }) {
		add(HealthDegraded, ProblemTransportPluginDown)
	}
	for _, l := range s.Rejected {
		if why := Problem(l.Why); !slices.Contains(h.Problems, why) {
			add(HealthDegraded, why)
		}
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
		if l.Refused > 0 {
			add(HealthDegraded, ProblemLinksRefused)
			break
		}
	}
	if e := s.Egress; e != nil && e.Interface != "" && e.Err != "" {
		add(HealthDegraded, ProblemEgressInterface)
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
	up, down := 0, 0
	for _, n := range dp.Neighbors {
		switch {
		case n.Up:
			up++
		case !slices.Contains(s.onlyP2P, n.Node):
			down++
		}
	}
	switch {
	case up == 0 && (len(dp.Neighbors) > 0 || s.NoEndpoint):
		add(HealthDown, ProblemNoLinkUp)
	case down > 0:
		add(HealthDegraded, ProblemNeighborDown)
	}
	// The node addresses alone route nothing to an exit or by the
	// split tunnel: none of their problems is the device's.
	routesAll := s.Mode != routetable.ModeLAN
	if routesAll {
		s.exitProblems(add)
	}
	if len(dp.Skipped) > 0 {
		add(HealthDegraded, ProblemSkipped)
	}
	if routesAll {
		s.splitTunnelProblems(add)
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
	if s.SpaceNamesUnresolved {
		add(HealthDegraded, ProblemSpaceNames)
	}
}

func (s Status) exitProblems(add func(HealthLevel, Problem)) {
	switch {
	case s.DefaultExitNodeUnanswered:
		add(HealthDown, ProblemExitNodeNoHandshake)
	case s.ExitNodesUnanswered > 0:
		add(HealthDegraded, ProblemExitNodeNoHandshake)
	}
}

func (s Status) splitTunnelProblems(add func(HealthLevel, Problem)) {
	if s.SplitTunnelUnavailable {
		add(HealthDegraded, ProblemSplitTunnelUnavailable)
	}
	if !s.RulesEnforced && s.SplitTunnel != "" {
		add(HealthDegraded, ProblemSplitTunnelNotEnforced)
	}
	if s.RulesIncomplete {
		add(HealthDegraded, ProblemSplitTunnelIncomplete)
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
