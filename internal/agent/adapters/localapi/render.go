package localapi

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// The renderers write what a Client returned, which is already sanitized.

// WriteStatus leaves out what nobody can act on; WriteJSON has it all.
func WriteStatus(w io.Writer, st *localapiv1.Status, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	line := func(format string, args ...any) { _, _ = fmt.Fprintf(tw, format+"\n", args...) }

	line("connection:\t%s", displayName(st.GetConnection()))
	if r := st.GetReach(); r != nil {
		line("reach:\t%s", reachText(r))
	}
	health := displayName(st.GetHealth().GetLevel())
	if p := problemsWithCauses(st.GetHealth()); len(p) > 0 {
		health += ": " + strings.Join(p, ", ")
	}
	line("health:\t%s", health)
	writeSpace(line, st)
	if n := st.GetMapsRefused(); n > 0 {
		line("maps refused:\t%d since the node started (the service's log says why)", n)
	}
	if v := st.GetAgentVersion(); v != "" {
		line("version:\t%s", v)
	}
	writeDeviceSettings(line, st)
	if st.GetLastRunCrashed() {
		line("last run:\tcrashed, or exited with an error (thinkpol diag shows its trace, as root)")
	}
	if st.GetLastRunUnreadable() {
		line("last run:\tits crash trace wasn't read (thinkpol diag says why, as root)")
	}
	if st.GetRetrying() {
		line("retrying:\tyes, see the service's log")
	}
	for _, wk := range st.GetWorkers() {
		line("worker:\t%s", workerText(wk, now))
	}
	if e := st.GetUplink(); e != nil {
		if e.GetInterface() == "" {
			why := e.GetError()
			if name := e.GetConfiguredInterface(); name != "" {
				why += ": " + name
			}
			line("uplink:\tnone (%s): members have no internet", why)
		} else {
			by := ""
			if st.GetIsolation() != "" {
				by = fmt.Sprintf(", forwarding %s/%s", onOff(e.GetForwarding4()), onOff(e.GetForwarding6()))
			}
			line("uplink:\t%s, ipv4 %s, ipv6 %s%s", e.GetInterface(), onOff(e.GetIpv4()), onOff(e.GetIpv6()), by)
		}
	}
	if ls := st.GetPublicListeners(); len(ls) > 0 {
		line("listeners:")
		for _, l := range ls {
			line("  %s\t%s", l.GetTransport(), listenerText(l))
		}
	}
	if dp := st.GetDataPlane(); dp != nil {
		writeDataPlane(line, dp, now)
	}
	switch st.GetDataPlaneError() {
	case "":
	case string(agent.DataPlaneNoAnswer):
		line("links:\tunknown, the worker did not answer")
	default:
		line("links:\tunknown, the worker's report can't be read")
	}
	return tw.Flush()
}

func writeSpace(line func(string, ...any), st *localapiv1.Status) {
	problems := st.GetHealth().GetProblems()
	switch {
	case slices.Contains(problems, string(agent.ProblemNoSpace)):
		line("space:\tnone yet: thinkpol join <join link> joins one")
	case slices.Contains(problems, string(agent.ProblemJoining)):
		line("space:\tnone yet, joining one: thinkpol join shows how it goes")
	default:
		line("space:\t%s, map version %d", st.GetSpaceId(), st.GetMapVersion())
	}
	if slices.Contains(problems, string(agent.ProblemRemoved)) && st.GetIsolation() == "" {
		line("removed:\tthe space's admin took this machine out. To come back, `thinkpol leave`, then join by a new link from the admin")
		if st.GetKillSwitch().GetActive() {
			line("\tThe kill switch lets nothing out meanwhile: `thinkpol kill-switch off` does")
		}
	}
}

func reachText(r *localapiv1.Reach) string {
	if r.GetEntryNodesUp() == 0 {
		return "none (no entry node answers)"
	}
	s := fmt.Sprintf("%d of %d entry nodes", r.GetEntryNodesUp(), r.GetEntryNodes())
	if r.GetVia() != "" {
		s += ", via " + r.GetVia()
	}
	return s
}

func workerText(wk *localapiv1.Worker, now time.Time) string {
	s := "not ready"
	if wk.GetReady() {
		s = "ready " + ago(wk.GetReadySince(), now)
	} else if wk.GetRestartAt() != nil {
		s = "restarting in " + round(wk.GetRestartAt().AsTime().Sub(now)).String()
	}
	if !wk.GetReady() && wk.GetLastExit() != "" {
		s += " (" + wk.GetLastExit() + ")"
	}
	if n := wk.GetStarts(); n > 1 {
		s += fmt.Sprintf(", restarts: %d", n-1)
	}
	return s
}

func listenerText(l *localapiv1.PublicListener) string {
	s := fmt.Sprintf("routed %d", l.GetRouted())
	for _, c := range []struct {
		what string
		n    uint64
	}{
		{"unauthenticated", l.GetUnauthenticated()},
		{"no space", l.GetNoSpace()},
		{"overloaded", l.GetStreamsOverloaded()},
		{"bound-closed", l.GetStreamsBoundClosed()},
		{"dropped by the kernel", l.GetSocketDrops()},
		{"refused links", uint64(l.GetRefused())},
	} {
		if c.n > 0 {
			s += fmt.Sprintf(", %s %d", c.what, c.n)
		}
	}
	return s
}

func writeDataPlane(line func(string, ...any), dp *localapiv1.DataPlane, now time.Time) {
	if !dp.GetIpv6() && dp.GetIpv6Off() != "" {
		line("ipv6:\toff in the tunnel (%s)", dp.GetIpv6Off())
	}
	if e := dp.GetLastApplyError(); e != "" {
		line("last apply:\tfailed at %s", e)
	}
	names := map[string]string{}
	for _, p := range dp.GetPeers() {
		names[p.GetNodeId()] = p.GetName()
	}
	name := func(id string) string { return cmp.Or(names[id], id) }
	writeLinks(line, dp.GetNeighbors(), name)
	writePeers(line, dp.GetPeers(), name, now)
	if ss := dp.GetSkipped(); len(ss) > 0 {
		line("not applied as written:")
		for _, s := range ss {
			line("  %s:\t%s", strings.TrimSpace(s.GetItem()+" "+name(s.GetNodeId())), s.GetReason())
		}
	}
	writeCounters(line, dp.GetCounters())
}

func writePeers(line func(string, ...any), ps []*localapiv1.Peer, name func(id string) string, now time.Time) {
	if len(ps) == 0 {
		return
	}
	line("peers:")
	for _, p := range ps {
		via := "no path in use"
		if hop := p.GetFirstHop(); hop == p.GetNodeId() {
			via = "direct"
		} else if hop != "" {
			via = "via " + name(hop)
		}
		hs := "no handshake"
		if p.GetLastHandshake() != nil {
			hs = "handshake " + ago(p.GetLastHandshake(), now)
		}
		line("  %s\t%s\t%s\t%s\trx %s\ttx %s", name(p.GetNodeId()), strings.Join(p.GetAddresses(), " "), via, hs,
			byteCount(p.GetRxBytes()), byteCount(p.GetTxBytes()))
	}
}

// linkSays has the words of the desktop and the phone app.
var linkSays = map[localapiv1.NeighborState]string{
	localapiv1.NeighborState_NEIGHBOR_STATE_CONNECTING: "connecting…",
	localapiv1.NeighborState_NEIGHBOR_STATE_NEVER_USED: "not used yet",
	localapiv1.NeighborState_NEIGHBOR_STATE_SUSPENDED:  "at rest",
	localapiv1.NeighborState_NEIGHBOR_STATE_DOWN:       "no answer",
}

func writeLinks(line func(string, ...any), ns []*localapiv1.Neighbor, name func(id string) string) {
	if len(ns) == 0 {
		return
	}
	line("links:")
	for _, n := range ns {
		up := n.GetState() == localapiv1.NeighborState_NEIGHBOR_STATE_UP
		state := linkSays[n.GetState()]
		if up {
			state = "up " + round(n.GetUpFor().AsDuration()).String()
		}
		var links []string
		for _, l := range n.GetLinks() {
			links = append(links, linkText(l, up))
		}
		line("  %s\t%s\trtt %s\t%s", name(n.GetNodeId()), state, rtt(n.GetRtt()), strings.Join(links, ", "))
	}
}

// linkText says of a link what its neighbor's line doesn't.
func linkText(l *localapiv1.Link, neighborUp bool) string {
	var notes []string
	switch {
	case !neighborUp:
	case !l.GetUp():
		notes = append(notes, "down")
	case !l.GetActive():
		notes = append(notes, "standby")
	}
	if h := l.GetHealth(); h == localapiv1.LinkHealth_LINK_HEALTH_DEGRADED || h == localapiv1.LinkHealth_LINK_HEALTH_DOWN && l.GetUp() {
		health := displayName(h)
		if r := l.GetHealthReason(); r != "" {
			health += ": " + r
		}
		notes = append(notes, health)
	}
	return l.GetTransport() + parenthesized(strings.Join(notes, ", "))
}

// LinksOver are the names of the nodes with a link up over transport. known is false
// if no data plane says: st is nil, or without its report.
func LinksOver(st *localapiv1.Status, transport string) (nodes []string, known bool) {
	names := map[string]string{}
	for _, p := range st.GetDataPlane().GetPeers() {
		names[p.GetNodeId()] = p.GetName()
	}
	for _, n := range st.GetDataPlane().GetNeighbors() {
		for _, l := range n.GetLinks() {
			if l.GetTransport() == transport && l.GetUp() {
				nodes = append(nodes, cmp.Or(names[n.GetNodeId()], n.GetNodeId()))
			}
		}
	}
	return nodes, st.GetDataPlane() != nil
}

// WritePlugins lists the config's plugins, nil if this user may not read it, and the
// running service's, st nil if none answers.
func WritePlugins(w io.Writer, installed map[string]string, st *localapiv1.Status) error {
	running := map[string]*localapiv1.TransportPlugin{}
	for _, p := range st.GetPlugins() {
		running[p.GetTransport()] = p
	}
	all := maps.Clone(running)
	for name := range installed {
		all[name] = running[name]
	}
	if len(all) == 0 {
		_, err := fmt.Fprintln(w, "No plugins. `thinkpol plugin add <file>` adds one.")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "NAME\tVERSION\tSTATE\tLINKS")
	for _, name := range slices.Sorted(maps.Keys(all)) {
		p, state := all[name], all[name].GetState()
		switch {
		case st == nil:
			state = "thinkpol isn't running"
		case p == nil:
			state = "added, runs once thinkpol restarts"
		}
		if _, in := installed[name]; !in && installed != nil {
			state += ", removed once thinkpol restarts"
		}
		links := "unknown"
		if nodes, known := LinksOver(st, name); known {
			links = fmt.Sprint(len(nodes))
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", name, cmp.Or(p.GetVersion(), "-"), state, links)
	}
	return tw.Flush()
}

func parenthesized(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

func writeCounters(line func(string, ...any), counters map[string]uint64) {
	if n := counters["path.forwarded_bytes"]; n > 0 {
		line("relayed:\t%s of other nodes' traffic", byteCount(n))
	}
	if n := counters["route_table.rules_ahead"]; n > 0 {
		line("route table:\t%d policy rules of other software come first and may route around the tunnel", n)
	}
	if n := counters["route_table.overlay_routes_ahead"]; n > 0 {
		line("route table:\t%d routes of other software take overlay addresses around the tunnel", n)
	}
	if n := counters["route_table.corrupt_records"]; n > 0 {
		left := "no route left that no record names"
		if u := counters["route_table.unowned_routes"]; u == 1 {
			left = "1 thinkpol route no record names (an owner already running when its record went bad still removes its own; otherwise it stays until reboot, unless it went with its owner's interface)"
		} else if u > 1 {
			left = fmt.Sprintf("%d thinkpol routes no record names (an owner already running when its record went bad still removes its own; the rest stay until reboot, unless they went with their owner's interface)", u)
		}
		line("route records:\t%d corrupt (see the log for which and why); %s", n, left)
	}
	var drops []string
	for _, name := range slices.Sorted(maps.Keys(counters)) {
		if v := counters[name]; v > 0 && counterKinds[name] == dropCounter {
			drops = append(drops, fmt.Sprintf("%s %d", name, v))
		}
	}
	if len(drops) > 0 {
		line("dropped:\t%s", strings.Join(drops, ", "))
	}
}

// A counter the table doesn't know (a newer service's) reads as a drop.
var counterKinds = func() map[string]counterKind {
	m := make(map[string]counterKind, len(dataPlaneCounters))
	for _, c := range dataPlaneCounters {
		m[c.name] = c.kind
	}
	return m
}()

func WriteSpaces(w io.Writer, spaces []*localapiv1.Space) error {
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, s := range spaces {
		mode, about := displayName(s.GetMode()), ""
		switch {
		case s.GetUnreadable():
			mode, about = "-", "unreadable"
		case s.GetActive():
			about = "active"
		}
		_, _ = fmt.Fprintf(t, "%s\t%s\t%s\t%s\n", cmp.Or(s.GetName(), "-"), s.GetId(), mode, about)
	}
	return t.Flush()
}

func WriteLogLines(w io.Writer, lines []string, missed uint64) error {
	if missed > 0 {
		if _, err := fmt.Fprintf(w, "... %d lines dropped from the log before they could be sent\n", missed); err != nil {
			return err
		}
	}
	for _, l := range lines {
		if _, err := fmt.Fprintln(w, l); err != nil {
			return err
		}
	}
	return nil
}

func problemsWithCauses(h *localapiv1.Health) []string {
	causes := map[string][]string{string(agent.ProblemDNSUnprotected): h.GetDnsCauses()}
	for _, l := range h.GetRejected() {
		causes[l.GetReason()] = append(causes[l.GetReason()], l.GetItem())
	}
	down := string(agent.ProblemTransportPluginDown)
	for _, p := range h.GetPluginsDown() {
		causes[down] = append(causes[down], p.GetItem()+": "+p.GetReason())
	}
	var out []string
	for _, p := range h.GetProblems() {
		out = append(out, p+parenthesized(strings.Join(causes[p], "; ")))
	}
	return out
}

func displayName(e protoreflect.Enum) string {
	return enumValueName(e.Descriptor(), e.Number())
}

func ago(t *timestamppb.Timestamp, now time.Time) string {
	if t == nil {
		return "never"
	}
	return round(now.Sub(t.AsTime())).String() + " ago"
}

func rtt(d *durationpb.Duration) string {
	if d == nil {
		return "-"
	}
	return d.AsDuration().Round(100 * time.Microsecond).String()
}

func round(d time.Duration) time.Duration { return max(d, 0).Round(time.Second) }

func byteCount(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func writeDeviceSettings(line func(string, ...any), st *localapiv1.Status) {
	if p := st.GetSplitTunnel(); p != "" {
		switch {
		case st.GetMode() == localapiv1.Mode_MODE_LAN:
			p += " (doesn't apply in mode lan)"
		case st.GetSplitTunnelUnavailable():
			p += " (unavailable in this space: failing closed)"
		case !st.GetRulesEnforced() && st.GetDataPlane() != nil:
			p += " (not enforced yet: laying it out failed, retrying)"
		case slices.Contains(st.GetHealth().GetProblems(), string(agent.ProblemSplitTunnelIncomplete)):
			p += " (in place; laying out the rest of it failed, retrying)"
		case !st.GetRulesEnforced():
			p += " (applies once connected)"
		}
		line("split tunnel:\t%s", p)
	}
	if len(st.GetExits()) > 1 {
		line("exit:\t%s", cmp.Or(st.GetExit(), "none: the space's rules keep the internet out of the tunnel"))
	}
	if st.GetMode() == localapiv1.Mode_MODE_LAN {
		line("mode:\tlan (only the other nodes' addresses go through the space; everything else follows the system's routing and resolves direct; the kill switch isn't applied and there is no IPv6 guard)")
	}
	if n := len(st.GetAddressRules()); n > 0 {
		line("address rules:\t%d (thinkpol address lists them)", n)
	}
	if st.GetIsolation() == "" {
		line("connect-on-boot:\t%s", onOff(st.GetConnectOnBoot()))
		if k := st.GetKillSwitch(); k != nil {
			line("kill switch:\t%s", KillSwitchText(k))
		}
	}
}

// SourceText says whose word a setting is (Status.sources), "" if the agent doesn't.
func SourceText(st *localapiv1.Status, key string) string {
	return map[domain.Source]string{
		domain.FromMember: "chosen here", domain.FromConfig: "from this machine's config.json", domain.FromSpace: "from the space", domain.BuiltIn: "built in",
	}[domain.Source(st.GetSources()[key])]
}

func KillSwitchText(k *localapiv1.KillSwitch) string {
	s := onOff(k.GetOn())
	if k.GetAllowLocalNetwork() {
		s += ", local network on"
		if lan := k.GetLocalNetworkSubnets(); len(lan) > 0 {
			s += " for " + strings.Join(lan, ", ")
		}
	} else {
		s += ", local network off"
	}
	switch {
	case k.GetError() == string(domain.KillSwitchNotApplied):
		s += " (not applied yet)"
	case !k.GetEnforced():
		s += " (not enforced: " + k.GetError() + ", retrying)"
	case k.GetActive() && !k.GetOn():
		s += " (held by the crash posture while the connection is meant up)"
	case k.GetActive():
		s += " (in place)"
	}
	return s
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
