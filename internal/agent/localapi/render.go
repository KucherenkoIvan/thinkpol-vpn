package localapi

import (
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
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// The renderers write what a Client returned, already sanitized, for a
// person; json.go's write it for a script.

// WriteStatus writes st as of now.
func WriteStatus(w io.Writer, st *localapiv1.Status, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	line := func(format string, args ...any) { _, _ = fmt.Fprintf(tw, format+"\n", args...) }

	line("state:\t%s", displayName(st.GetConnection()))
	health := displayName(st.GetHealth().GetLevel())
	if p := st.GetHealth().GetProblems(); len(p) > 0 {
		health += ": " + strings.Join(problemsWithCauses(p, st.GetHealth().GetDnsCauses()), ", ")
	}
	line("health:\t%s", health)
	space := st.GetSpaceId()
	if st.GetRemoved() {
		space += " (removed from it)"
	}
	line("space:\t%s, map version %d", space, st.GetMapVersion())
	if n := st.GetMapsRefused(); n > 0 {
		line("maps refused:\t%d since the node started (the service's log says why)", n)
	}
	line("mode:\t%s", displayName(st.GetMode()))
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
	if dp := st.GetDataPlane(); dp != nil {
		writeDataPlane(line, dp, now)
	}
	if ws := st.GetWorkers(); len(ws) > 0 {
		line("workers:")
		for _, wk := range ws {
			s := "not ready"
			if wk.GetReady() {
				s = "ready " + ago(wk.GetReadySince(), now)
			} else if wk.GetRestartAt() != nil {
				s = "restarting in " + round(wk.GetRestartAt().AsTime().Sub(now)).String()
			}
			if !wk.GetReady() && wk.GetLastExit() != "" {
				s += " (" + wk.GetLastExit() + ")"
			}
			line("  %s\t%s\t%d starts", wk.GetSpaceId(), s, wk.GetStarts())
		}
	}
	if e := st.GetUplink(); e != nil {
		if e.GetInterface() == "" {
			line("uplink:\tnone (%s): no space has egress", e.GetError())
		} else {
			line("uplink:\t%s, ipv4 %s, ipv6 %s, forwarding %s/%s", e.GetInterface(),
				onOff(e.GetIpv4()), onOff(e.GetIpv6()), onOff(e.GetForwarding4()), onOff(e.GetForwarding6()))
		}
	}
	if ls := st.GetPublicListeners(); len(ls) > 0 {
		line("public listeners:")
		for _, l := range ls {
			line("  %s\trouted %d\tunauthenticated %d\tno space %d\toverloaded %d\tbound-closed %d\trejected links %d",
				l.GetTransport(), l.GetRouted(), l.GetUnauthenticated(), l.GetNoSpace(), l.GetStreamsOverloaded(), l.GetStreamsBoundClosed(), l.GetRejected())
		}
	}
	return tw.Flush()
}

func writeDataPlane(line func(string, ...any), dp *localapiv1.DataPlane, now time.Time) {
	ipv6 := "on"
	if !dp.GetIpv6() {
		ipv6 = "off"
		if dp.GetIpv6Off() != "" {
			ipv6 += " (" + dp.GetIpv6Off() + ")"
		}
	}
	if name := dp.GetInterface(); name != "" {
		line("interface:\t%s", name)
	}
	line("overlay:\tmtu %d, ipv6 %s, %d listeners", dp.GetMtu(), ipv6, dp.GetListeners())
	if e := dp.GetLastApplyError(); e != "" {
		line("last apply:\tfailed at %s", e)
	}
	if es := dp.GetEgresses(); len(es) > 0 {
		names := make([]string, 0, len(es))
		for _, e := range es {
			names = append(names, fmt.Sprintf("%s (mtu %d)", e.GetName(), e.GetMtu()))
		}
		line("egresses:\t%s", strings.Join(names, ", "))
	}
	writePeers(line, dp.GetPeers(), now)
	writeNeighbors(line, dp.GetNeighbors())
	if ss := dp.GetSkipped(); len(ss) > 0 {
		line("skipped from the map:")
		for _, s := range ss {
			line("  %s %s:\t%s", s.GetItem(), s.GetNodeId(), s.GetReason())
		}
	}
	writeCounters(line, dp.GetCounters())
}

func writePeers(line func(string, ...any), ps []*localapiv1.Peer, now time.Time) {
	if len(ps) == 0 {
		return
	}
	line("peers:")
	for _, p := range ps {
		via := "no path yet"
		if hop := p.GetFirstHop(); hop == p.GetNodeId() {
			via = "direct"
		} else if hop != "" {
			via = "via " + hop
		}
		hs := "no handshake"
		if p.GetLastHandshake() != nil {
			hs = "handshake " + ago(p.GetLastHandshake(), now)
		}
		line("  %s\t%s\t%s\t%s\trx %s\ttx %s", p.GetNodeId(), strings.Join(p.GetAddresses(), " "), via, hs,
			byteCount(p.GetRxBytes()), byteCount(p.GetTxBytes()))
	}
}

func writeNeighbors(line func(string, ...any), ns []*localapiv1.Neighbor) {
	if len(ns) == 0 {
		return
	}
	line("neighbors:")
	for _, n := range ns {
		state := "down"
		if n.GetUp() {
			state = "up " + round(n.GetUpFor().AsDuration()).String()
		}
		var links []string
		for _, l := range n.GetLinks() {
			var flags []string
			if l.GetDialed() {
				flags = append(flags, "dialed")
			}
			if l.GetActive() {
				flags = append(flags, "active")
			}
			if l.GetUp() {
				flags = append(flags, "up")
			}
			if h := l.GetHealth(); h != localapiv1.LinkHealth_LINK_HEALTH_UNSPECIFIED {
				health := displayName(h)
				if r := l.GetHealthReason(); r != "" {
					health += ": " + r
				}
				flags = append(flags, health)
			}
			desc := strings.Join(flags, " ")
			if d := l.GetDiag(); len(d) > 0 {
				var kv []string
				for _, k := range slices.Sorted(maps.Keys(d)) {
					kv = append(kv, k+"="+d[k])
				}
				if desc != "" {
					desc += "; "
				}
				desc += strings.Join(kv, " ")
			}
			links = append(links, l.GetTransport()+" ("+desc+")")
		}
		if tried := n.GetRedialsTried(); tried > 0 {
			links = append(links, fmt.Sprintf("redialed on loss %d (moved %d, kept %d)", tried, n.GetRedialsMoved(), n.GetRedialsKept()))
		}
		line("  %s\t%s\trtt %s\t%s", n.GetNodeId(), state, rtt(n.GetRtt()), strings.Join(links, ", "))
	}
}

// nonzero lists the counters prefix+name that aren't zero, as "name n",
// in the order given; "" if all are.
func nonzero(counters map[string]uint64, prefix string, names ...string) string {
	var parts []string
	for _, name := range names {
		if v := counters[prefix+name]; v > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", name, v))
		}
	}
	return strings.Join(parts, ", ")
}

// parenthesized is s in parentheses after a space, "" for "".
func parenthesized(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

// writeCounters writes the route table's counters, and the nonzero drops.
func writeCounters(line func(string, ...any), counters map[string]uint64) {
	if n := counters["route_table.routes"]; n > 0 {
		line("route table:\t%d routes, re-applied %d times%s", n, counters["route_table.reapplies"],
			parenthesized(nonzero(counters, ReappliesPrefix, RouteTableTriggers()...)))
		if events := nonzero(counters, EventsPrefix, RouteTableEvents()...); events != "" {
			line("\trouting events seen: %s", events)
		}
		if ahead := counters["route_table.rules_ahead"]; ahead > 0 {
			line("\t%d policy rules of other software come first and may route around the tunnel", ahead)
		}
		if ahead := counters["route_table.overlay_routes_ahead"]; ahead > 0 {
			line("\t%d routes of other software take overlay addresses around the tunnel", ahead)
		}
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
	var drops, refusals []string
	for _, name := range slices.Sorted(maps.Keys(counters)) {
		v := counters[name]
		switch {
		case v > 0 && counterKinds[name] == dropCounter:
			drops = append(drops, fmt.Sprintf("%s %d", name, v))
		case v > 0 && counterKinds[name] == refusedCounter:
			refusals = append(refusals, fmt.Sprintf("%s %d", name, v))
		}
	}
	if len(drops) > 0 {
		line("dropped:\t%s", strings.Join(drops, ", "))
	}
	if len(refusals) > 0 {
		line("refused:\t%s", strings.Join(refusals, ", "))
	}
}

// counterKinds are dataPlaneCounters' kinds by name; a counter the table
// doesn't know (a newer service's) is a drop.
var counterKinds = func() map[string]counterKind {
	m := make(map[string]counterKind, len(dataPlaneCounters))
	for _, c := range dataPlaneCounters {
		m[c.name] = c.kind
	}
	return m
}()

// WriteSpaces writes the spaces, the active one marked.
func WriteSpaces(w io.Writer, spaces []*localapiv1.Space) error {
	for _, s := range spaces {
		mark := ""
		if s.GetActive() {
			mark = "  (active)"
		}
		if _, err := fmt.Fprintf(w, "%s%s\n", s.GetId(), mark); err != nil {
			return err
		}
	}
	return nil
}

// WriteLogLines writes log lines, after a note of how many were missed.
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

// problemsWithCauses are problems with dns_not_protected followed by its
// causes in parentheses, when the status names any.
func problemsWithCauses(problems, dnsCauses []string) []string {
	if len(dnsCauses) == 0 {
		return problems
	}
	out := slices.Clone(problems)
	for i, p := range out {
		if p == string(agent.ProblemDNSUnprotected) {
			out[i] = p + " (" + strings.Join(dnsCauses, "; ") + ")"
		}
	}
	return out
}

// displayName is e's name as WriteStatus prints it, the JSON's
// spelling: a value the schema doesn't know (a newer service's) is
// "unknown".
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

// writeDeviceSettings writes a device's rule preset and toggles.
func writeDeviceSettings(line func(string, ...any), st *localapiv1.Status) {
	if p := st.GetRulePreset(); p != "" {
		switch {
		case st.GetRouteScope() == localapiv1.RouteScope_ROUTE_SCOPE_OVERLAY:
			p += " (doesn't apply: this device routes the overlay alone)"
		case st.GetRulePresetUnavailable():
			p += " (unavailable in this space: failing closed)"
		case !st.GetRulesEnforced() && st.GetDataPlane() != nil:
			p += " (not enforced yet: laying it out failed, retrying)"
		case slices.Contains(st.GetHealth().GetProblems(), string(agent.ProblemPresetIncomplete)):
			p += " (in place; laying out the rest of it failed, retrying)"
		case !st.GetRulesEnforced():
			p += " (applies once connected)"
		}
		line("rule preset:\t%s", p)
	}
	if st.GetRouteScope() == localapiv1.RouteScope_ROUTE_SCOPE_OVERLAY {
		line("routes:\toverlay only (the other nodes' addresses; everything else follows the system's routing and resolves direct; no kill switch or IPv6 guard)")
	}
	if st.GetMode() != localapiv1.Mode_MODE_SERVER {
		line("connect-on-boot:\t%s", onOff(st.GetConnectOnBoot()))
		if k := st.GetKillSwitch(); k != nil {
			line("kill switch:\t%s", KillSwitchText(k))
		}
	}
}

// KillSwitchText says what the kill switch does now: its toggles, and
// whether its rules are in place as meant.
func KillSwitchText(k *localapiv1.KillSwitch) string {
	s := onOff(k.GetOn())
	if k.GetAllowLan() {
		s += ", allow-LAN on"
	} else {
		s += ", allow-LAN off"
	}
	switch {
	case k.GetError() == string(agent.KillSwitchNotApplied):
		s += " (not applied yet)"
	case k.GetError() == string(agent.KillSwitchOverlayRoutes):
		s += " (not applied: this device routes the overlay alone; turn it off)"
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
