package localapi

import (
	"cmp"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/idna"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// statusProto copies only what agent.Status holds, which is free of public
// addresses, keys and secrets by construction. What comes from the map, a
// transport or a worker is sanitized here too, besides by every client.
func statusProto(st agent.Status, version string) *localapiv1.Status {
	h := st.Health()
	out := &localapiv1.Status{
		Isolation:  string(st.Isolation),
		SpaceId:    idString(st.Space),
		MapVersion: st.MapVersion, MapsRefused: st.MapsRefused,
		Removed:     st.Removed,
		Connection:  connectionStateProto(st.Connection),
		Retrying:    st.Retrying,
		Health:      &localapiv1.Health{Level: healthProto(h.Level), Problems: problemCodes(h.Problems), DnsCauses: dnsCauses(st), Rejected: rejected(st), PluginsDown: pluginsDown(st)},
		SplitTunnel: st.SplitTunnel, RulesEnforced: st.RulesEnforced, SplitTunnelUnavailable: st.SplitTunnelUnavailable,
		ConnectOnBoot: st.ConnectOnBoot, Mode: modeProto(st.Mode), LastRunCrashed: st.LastRunCrashed, LastRunUnreadable: st.LastRunUnreadable,
		AgentVersion: version, DataPlaneError: string(st.DataPlaneError), Plugins: plugins(st),
		SpaceName: st.SpaceName, Apps: st.Apps, Sources: map[string]string{},
	}
	for key, from := range st.Sources {
		out.Sources[key] = string(from)
	}
	for _, s := range st.Spaces {
		out.Spaces = append(out.Spaces, &localapiv1.Space{Id: s.ID.String(), Active: s.Active, Name: s.Name, Mode: modeProto(s.Mode), Unreadable: s.Unreadable})
	}
	for _, r := range st.AddressRules {
		own := &localapiv1.AddressRule{Action: addressActions[r.Action]}
		if r.Match.Kind == netmap.MatchDomainSuffix {
			own.Name = siteText(r.Match)
		} else {
			own.Prefix = r.Match.Prefix.String()
		}
		out.AddressRules = append(out.AddressRules, own)
	}
	if r := st.Reach(); r != nil {
		out.Reach = &localapiv1.Reach{EntryNodesUp: uint32(r.Up), EntryNodes: uint32(r.Total), Via: r.Via}
	}
	if !st.ClosedOff() {
		k := st.KillSwitch
		out.KillSwitch = &localapiv1.KillSwitch{On: k.On, AllowLocalNetwork: k.AllowLocalNetwork, Active: k.Active, Enforced: k.Enforced, Error: string(k.Error)}
		for _, p := range k.LocalNetwork {
			out.KillSwitch.LocalNetworkSubnets = append(out.KillSwitch.LocalNetworkSubnets, p.String())
		}
		out.Exit = st.Exit
		for _, name := range st.Exits {
			out.Exits = append(out.Exits, &localapiv1.Exit{Name: name})
		}
		for _, r := range st.EntryNodes {
			rp := &localapiv1.EntryNode{NodeId: idString(r.ID), Name: r.Name, Choice: &localapiv1.TransportChoice{Off: r.Choice.Off, Order: r.Choice.Order}}
			for _, t := range r.Transports {
				rp.Transports = append(rp.Transports, &localapiv1.EntryNodeTransport{Transport: t.Name, FallbackOnly: t.FallbackOnly})
			}
			out.EntryNodes = append(out.EntryNodes, rp)
		}
	}
	if dp := st.DataPlane; dp != nil {
		out.DataPlane = dataPlaneProto(dp, st.Listeners, st.Interface)
		out.DataPlane.Skipped = append(out.DataPlane.Skipped, rulesSkipped(st.Mode, dp)...)
	}
	for _, w := range st.Workers {
		out.Workers = append(out.Workers, &localapiv1.Worker{
			SpaceId: idString(w.Space), Ready: w.Ready, Starts: uint32(w.Starts),
			ReadySince: timestamp(w.ReadySince), RestartAt: timestamp(w.RestartAt),
			LastExit: string(w.LastExit),
		})
	}
	if e := st.Egress; e != nil {
		out.Uplink = &localapiv1.Uplink{
			Interface: e.Uplink, Ipv4: e.IPv4, Ipv6: e.IPv6,
			Forwarding4: e.Forwarding4, Forwarding6: e.Forwarding6, Error: string(e.Err), ConfiguredInterface: e.Interface,
		}
	}
	for _, l := range st.PublicListeners {
		out.PublicListeners = append(out.PublicListeners, &localapiv1.PublicListener{
			Transport: l.Transport, Routed: l.Routed, Unauthenticated: l.Unauthenticated, NoSpace: l.NoSpace,
			StreamsOverloaded: l.StreamsOverloaded, StreamsBoundClosed: l.StreamsBoundClosed,
			SocketDrops: l.SocketDrops, Refused: uint32(l.Refused),
		})
	}
	return sanitized(out)
}

var joinStates = map[domain.JoinState]localapiv1.JoinState{
	domain.JoinConnecting: localapiv1.JoinState_JOIN_STATE_CONNECTING,
	domain.JoinWaiting:    localapiv1.JoinState_JOIN_STATE_WAITING,
	domain.JoinApproved:   localapiv1.JoinState_JOIN_STATE_APPROVED,
	domain.JoinJoined:     localapiv1.JoinState_JOIN_STATE_JOINED,
	domain.JoinUsed:       localapiv1.JoinState_JOIN_STATE_USED,
	domain.JoinDeclined:   localapiv1.JoinState_JOIN_STATE_DECLINED,
	domain.JoinEnded:      localapiv1.JoinState_JOIN_STATE_ENDED,
}

var joinFailures = map[domain.JoinFailure]localapiv1.JoinFailure{
	domain.JoinUnreachable: localapiv1.JoinFailure_JOIN_FAILURE_UNREACHABLE,
	domain.JoinNoMap:       localapiv1.JoinFailure_JOIN_FAILURE_NO_MAP,
}

func joinProgressProto(p domain.JoinProgress) *localapiv1.JoinProgress {
	return &localapiv1.JoinProgress{State: joinStates[p.State], JoinCode: p.JoinCode, Until: timestamp(p.Until), Failure: joinFailures[p.Failure], FailedAt: timestamp(p.FailedAt)}
}

func problemCodes(ps []agent.Problem) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, string(p))
	}
	return out
}

func dataPlaneProto(dp *dataplane.Status, listeners int, iface string) *localapiv1.DataPlane {
	out := &localapiv1.DataPlane{
		Mtu: uint32(dp.MTU), Ipv6: dp.IPv6, Ipv6Off: string(dp.IPv6Off), LastApplyError: string(dp.LastApplyError),
		Listeners: uint32(listeners), Interface: iface,
		Counters: map[string]uint64{},
	}
	routeTable := dp.RouteTable.Enforced || dp.RouteTable.Error != ""
	for _, c := range dataPlaneCounters {
		if c.kind != routeTableCounter || routeTable {
			out.Counters[c.name] = c.of(dp)
		}
	}
	for _, p := range dp.Peers {
		pp := &localapiv1.Peer{
			NodeId: idString(p.ID), Name: p.Name, Device: p.Device, FirstHop: idString(p.FirstHop),
			LastHandshake: timestamp(p.LastHandshake), RxBytes: p.RxBytes, TxBytes: p.TxBytes,
		}
		for _, a := range p.Addresses {
			pp.Addresses = append(pp.Addresses, a.String())
		}
		out.Peers = append(out.Peers, pp)
	}
	for _, n := range dp.Neighbors {
		np := &localapiv1.Neighbor{
			NodeId: idString(netmap.NodeID(n.Node)), State: neighborState(n.State), UpFor: duration(n.UpFor), UpSince: timestamp(n.UpSince), Rtt: duration(n.RTT), Dialed: n.Dialed,
			Redials: n.Redials, DownSince: timestamp(n.DownSince), LastFailure: string(n.LastFailure),
		}
		for _, l := range n.Links {
			lp := &localapiv1.Link{
				Transport: l.Transport, Dialed: l.Dialed, Endpoint: int32(l.Endpoint), Active: l.Active, Up: l.Up,
				UpFor: duration(l.UpFor), Rtt: duration(l.RTT), MinRtt: duration(l.MinRTT), PacketsIn: l.PacketsIn, PacketsOut: l.PacketsOut,
				BytesIn: l.BytesIn, BytesOut: l.BytesOut, QueueFull: l.QueueFull,
				WgControlQueueFull: l.WGControlQueueFull, QueueExpired: l.QueueExpired, Diag: maps.Clone(l.Diag),
			}
			if l.HealthPulled {
				lp.Health, lp.HealthReason = linkHealth(l.Health.Health), l.Health.Reason
			}
			np.Links = append(np.Links, lp)
		}
		out.Neighbors = append(out.Neighbors, np)
	}
	for _, e := range dp.Egresses {
		out.Egresses = append(out.Egresses, &localapiv1.Egress{
			Name: e.Name, Mtu: uint32(e.MTU), Queued: uint32(e.Queued), Routed: e.Routed, Delivered: e.Delivered,
			NotLocal: e.NotLocal, QueueFull: e.QueueFull, TooLarge: e.TooLarge,
		})
	}
	for _, s := range dp.Skipped {
		out.Skipped = append(out.Skipped, &localapiv1.Skip{NodeId: idString(s.Node), Item: s.What.String(), Reason: s.Reason.String()})
	}
	return out
}

// rulesSkipped are the rules that don't do here what they say.
func rulesSkipped(mode domain.Mode, dp *dataplane.Status) (out []*localapiv1.Skip) {
	if mode != domain.ModeLAN {
		for _, s := range dp.Rules.Skipped {
			out = append(out, &localapiv1.Skip{Item: fmt.Sprintf("%v rule %d", s.Origin, s.Index+1), Reason: s.Reason.String()})
		}
	}
	why := map[dataplane.SitesProblem]string{
		dataplane.SitesRefused:    "the system doesn't take their addresses, so they don't open; retrying",
		dataplane.SitesUnanswered: "a strict rp_filter drops their answers: run sysctl -w net.ipv4.conf.all.src_valid_mark=1",
		dataplane.SitesTaken:      "another program has addresses in 198.18.0.0/15, which they need: stop it, or have it use others",
	}[dp.RouteTable.Sites]
	if why != "" {
		out = append(out, &localapiv1.Skip{Item: "sites that go direct by name", Reason: why})
	}
	return out
}

type counterKind uint8

const (
	dropCounter counterKind = iota
	// trafficCounter counts nothing dropped.
	trafficCounter
	// routeTableCounter is sent only in route-table mode, enforced or failing
	// to be.
	routeTableCounter
)

type dataPlaneCounter struct {
	name string
	kind counterKind
	of   func(dp *dataplane.Status) uint64
}

var dataPlaneCounters = append([]dataPlaneCounter{
	{"router.routed", trafficCounter, func(dp *dataplane.Status) uint64 { return dp.Router.Routed }},
	{"router.delivered", trafficCounter, func(dp *dataplane.Status) uint64 { return dp.Router.Delivered }},
	{"router.not_local", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.NotLocal }},
	{"router.forwarded", trafficCounter, func(dp *dataplane.Status) uint64 { return dp.Router.Forwarded }},
	{"router.no_route", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.NoRoute }},
	{"router.blocked", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.Blocked }},
	{"router.malformed", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.Malformed }},
	{"router.too_large", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.TooLarge }},
	{"router.queue_full", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.QueueFull }},
	{"router.read_errors", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.ReadErrors }},
	{"router.direct", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.Direct }},
	{"router.reflected", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.Reflected }},
	{"router.reflect_failed", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.ReflectFailed }},
	{"router.foreign_source", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.ForeignSource }},
	{"router.broadcasts_heard", trafficCounter, func(dp *dataplane.Status) uint64 { return dp.Router.Heard }},
	{"router.broadcasts_kept_back", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.KeptBack }},
	{"router.broadcasts_over_limit", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Router.OverLimit }},
	{"path.sent", trafficCounter, func(dp *dataplane.Status) uint64 { return dp.Path.Sent }},
	{"path.delivered", trafficCounter, func(dp *dataplane.Status) uint64 { return dp.Path.Delivered }},
	{"path.forwarded", trafficCounter, func(dp *dataplane.Status) uint64 { return dp.Path.Forwarded }},
	{"path.forwarded_bytes", trafficCounter, func(dp *dataplane.Status) uint64 { return dp.Path.ForwardedBytes }},
	{"path.no_route", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.NoRoute }},
	{"path.spoofed", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.Spoofed }},
	{"path.hop_limit", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.HopLimit }},
	{"path.no_path", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.NoPath }},
	{"path.unknown_peer", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.UnknownPeer }},
	{"path.queue_full", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.QueueFull }},
	{"path.wg_control_queue_full", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.WGControlQueueFull }},
	{"path.queue_expired", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.QueueExpired }},
	{"path.malformed", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.Malformed }},
	{"path.other_space", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.OtherSpace }},
	{"path.too_large", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.TooLarge }},
	{"path.write_failed", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.WriteFailed }},
	{"path.read_failed", dropCounter, func(dp *dataplane.Status) uint64 { return dp.Path.ReadFailed }},
	{"path.control_sent", trafficCounter, func(dp *dataplane.Status) uint64 { return dp.Path.ControlSent }},
	{"path.control_received", trafficCounter, func(dp *dataplane.Status) uint64 { return dp.Path.ControlReceived }},
	{"path.unsent_bound_refused", trafficCounter, func(dp *dataplane.Status) uint64 { return dp.Path.UnsentBoundRefused }},
	{"interface.reapplies", trafficCounter, func(dp *dataplane.Status) uint64 { return dp.InterfaceReapplies }},
	{"route_table.routes", routeTableCounter, func(dp *dataplane.Status) uint64 { return uint64(dp.RouteTable.Routes) }},
	{"route_table.reapplies", routeTableCounter, func(dp *dataplane.Status) uint64 { return dp.RouteTable.Reapplies }},
	{"route_table.rules_ahead", routeTableCounter, func(dp *dataplane.Status) uint64 { return uint64(dp.RouteTable.RulesAhead) }},
	{"route_table.overlay_routes_ahead", routeTableCounter, func(dp *dataplane.Status) uint64 { return uint64(dp.RouteTable.OverlayAhead) }},
	{"route_table.corrupt_records", routeTableCounter, func(dp *dataplane.Status) uint64 { return uint64(dp.RouteTable.CorruptRecords) }},
	{"route_table.unowned_routes", routeTableCounter, func(dp *dataplane.Status) uint64 { return uint64(dp.RouteTable.UnownedRoutes) }},
}, routeTableSplitCounters()...)

func idString[ID interface {
	String() string
	IsZero() bool
}](id ID) string {
	if id.IsZero() {
		return ""
	}
	return id.String()
}

func timestamp(t time.Time) *timestamppb.Timestamp {
	ts := timestamppb.New(t)
	// A worker's may be anything, and one invalid fails the whole JSON.
	if t.IsZero() || !ts.IsValid() {
		return nil
	}
	return ts
}

func duration(d time.Duration) *durationpb.Duration {
	if d == 0 {
		return nil
	}
	return durationpb.New(d)
}

func modeProto(r domain.Mode) localapiv1.Mode {
	switch r {
	case domain.ModeTunnel:
		return localapiv1.Mode_MODE_TUNNEL
	case domain.ModeLAN:
		return localapiv1.Mode_MODE_LAN
	}
	return localapiv1.Mode_MODE_UNSPECIFIED
}

var addressActions = map[netmap.Action]localapiv1.AddressAction{
	netmap.Direct: localapiv1.AddressAction_ADDRESS_ACTION_DIRECT,
	rules.ToExit:  localapiv1.AddressAction_ADDRESS_ACTION_TUNNEL,
	netmap.Block:  localapiv1.AddressAction_ADDRESS_ACTION_BLOCK,
}

// addressRules has the sites first, those with more labels ahead: a site is always meant
// more narrowly than whatever address it is at.
func addressRules(in []*localapiv1.AddressRule) ([]netmap.Rule, error) {
	if len(in) > rules.MaxLocalRules {
		return nil, &Refusal{Code: BadAddressRule}
	}
	var out []netmap.Rule
	for _, r := range in {
		var rule netmap.Rule
		p, err := parsePrefix(r.GetPrefix())
		rule.Match = netmap.Match{Kind: netmap.MatchCIDR, Prefix: p}
		both := r.GetName() != "" && r.GetPrefix() != ""
		if r.GetName() != "" {
			rule.Match, err = parseSite(r.GetName())
		}
		if err != nil || both {
			return nil, &Refusal{Code: BadAddressRule}
		}
		for a, v := range addressActions {
			if v == r.GetAction() {
				rule.Action = a
			}
		}
		if rule.Action == (netmap.Action{}) {
			return nil, &Refusal{Code: BadAddressRule}
		}
		out = append(out, rule)
	}
	labels := func(r netmap.Rule) int { return strings.Count(r.Match.Value+".", ".") }
	slices.SortStableFunc(out, func(a, b netmap.Rule) int {
		if a.Match.Kind != b.Match.Kind {
			return int(b.Match.Kind) - int(a.Match.Kind) // a domain suffix, then a prefix
		}
		return labels(b) - labels(a)
	})
	return out, nil
}

// parseSite takes a name in any alphabet, and nothing that looks like an address or a whole
// top-level domain.
func parseSite(s string) (netmap.Match, error) {
	name, err := idna.Lookup.ToASCII(strings.TrimSuffix(s, "."))
	if err != nil {
		return netmap.Match{}, err
	}
	last := name[strings.LastIndexByte(name, '.')+1:]
	if last == name || strings.Trim(last, "0123456789") == "" {
		return netmap.Match{}, fmt.Errorf("%q names no site", s)
	}
	return netmap.ParseMatch("domain-suffix:" + name)
}

// siteText is the name as its owner writes it.
func siteText(m netmap.Match) string {
	name, _ := idna.Display.ToUnicode(m.Value)
	return name
}

// parsePrefix takes an address too, and drops host bits.
func parsePrefix(s string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		s = netip.PrefixFrom(a, a.BitLen()).String()
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return p, err
	}
	m, err := netmap.ParseMatch("cidr:" + p.Masked().String())
	return m.Prefix, err
}

func ConnectionStateOf(t localapiv1.ConnectionState) domain.ConnectionState {
	switch t {
	case localapiv1.ConnectionState_CONNECTION_STATE_STARTING:
		return domain.ConnectionStarting
	case localapiv1.ConnectionState_CONNECTION_STATE_RUNNING:
		return domain.ConnectionRunning
	case localapiv1.ConnectionState_CONNECTION_STATE_SERVING:
		return domain.ConnectionServing
	case localapiv1.ConnectionState_CONNECTION_STATE_RETRYING:
		return domain.ConnectionRetrying
	case localapiv1.ConnectionState_CONNECTION_STATE_REMOVED:
		return domain.ConnectionRemoved
	}
	return domain.ConnectionStopped
}

func connectionStateProto(t domain.ConnectionState) localapiv1.ConnectionState {
	switch t {
	case domain.ConnectionStopped:
		return localapiv1.ConnectionState_CONNECTION_STATE_STOPPED
	case domain.ConnectionStarting:
		return localapiv1.ConnectionState_CONNECTION_STATE_STARTING
	case domain.ConnectionRunning:
		return localapiv1.ConnectionState_CONNECTION_STATE_RUNNING
	case domain.ConnectionServing:
		return localapiv1.ConnectionState_CONNECTION_STATE_SERVING
	case domain.ConnectionRetrying:
		return localapiv1.ConnectionState_CONNECTION_STATE_RETRYING
	case domain.ConnectionRemoved:
		return localapiv1.ConnectionState_CONNECTION_STATE_REMOVED
	}
	return localapiv1.ConnectionState_CONNECTION_STATE_UNSPECIFIED
}

func dnsCauses(st agent.Status) []string {
	if !st.Names.Unprotected || st.DataPlane == nil {
		return nil
	}
	return slices.Clone(st.Names.Causes)
}

func rejected(st agent.Status) []*localapiv1.Skip {
	var out []*localapiv1.Skip
	for _, l := range st.Rejected {
		out = append(out, &localapiv1.Skip{Item: l.What, Reason: string(l.Why)})
	}
	return out
}

func pluginsDown(st agent.Status) []*localapiv1.Skip {
	var out []*localapiv1.Skip
	for _, p := range st.Plugins {
		if p.Down != "" {
			out = append(out, &localapiv1.Skip{Item: p.Transport, Reason: string(p.Down)})
		}
	}
	return out
}

func plugins(st agent.Status) []*localapiv1.TransportPlugin {
	var out []*localapiv1.TransportPlugin
	for _, p := range st.Plugins {
		state := cmp.Or(string(p.Down), "not_running")
		if p.Running {
			state = "running"
		}
		out = append(out, &localapiv1.TransportPlugin{Transport: p.Transport, Version: p.Version, State: state})
	}
	return out
}

func healthProto(l agent.HealthLevel) localapiv1.HealthLevel {
	switch l {
	case agent.HealthOK:
		return localapiv1.HealthLevel_HEALTH_LEVEL_OK
	case agent.HealthDegraded:
		return localapiv1.HealthLevel_HEALTH_LEVEL_DEGRADED
	case agent.HealthDown:
		return localapiv1.HealthLevel_HEALTH_LEVEL_DOWN
	}
	return localapiv1.HealthLevel_HEALTH_LEVEL_UNSPECIFIED
}

func neighborState(s path.State) localapiv1.NeighborState {
	switch s {
	case path.Down:
		return localapiv1.NeighborState_NEIGHBOR_STATE_DOWN
	case path.Up:
		return localapiv1.NeighborState_NEIGHBOR_STATE_UP
	case path.Connecting:
		return localapiv1.NeighborState_NEIGHBOR_STATE_CONNECTING
	case path.NeverUsed:
		return localapiv1.NeighborState_NEIGHBOR_STATE_NEVER_USED
	case path.Suspended:
		return localapiv1.NeighborState_NEIGHBOR_STATE_SUSPENDED
	}
	return localapiv1.NeighborState_NEIGHBOR_STATE_UNSPECIFIED
}

func linkHealth(h transport.Health) localapiv1.LinkHealth {
	switch h {
	case transport.Healthy:
		return localapiv1.LinkHealth_LINK_HEALTH_HEALTHY
	case transport.Degraded:
		return localapiv1.LinkHealth_LINK_HEALTH_DEGRADED
	case transport.Down:
		return localapiv1.LinkHealth_LINK_HEALTH_DOWN
	}
	return localapiv1.LinkHealth_LINK_HEALTH_UNSPECIFIED
}
