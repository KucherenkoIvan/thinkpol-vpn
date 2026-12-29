package localapi

import (
	"bytes"
	"errors"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"io"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/tuntest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// bytesTUN reports writes as Linux's TUN does: in bytes, not packets.
type bytesTUN struct{ tun.Device }

func (b bytesTUN) Write(bufs [][]byte, offset int) (int, error) {
	if _, err := b.Device.Write(bufs, offset); err != nil {
		return 0, err
	}
	n := 0
	for _, p := range bufs {
		n += len(p) - offset
	}
	return n, nil
}

// The local API and `thinkpol status` carry the router's delivered and
// forwarded counts as packets, on a TUN that reports its writes in bytes,
// and as traffic, not drops.
func TestDeliveredPacketsReachTheStatus(t *testing.T) {
	ch := tuntest.NewChannelTUN()
	r := router.New(bytesTUN{ch.TUN()})
	t.Cleanup(func() { _ = r.Close() })
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case <-ch.Inbound:
			case <-stop:
				return
			}
		}
	}()
	e, err := r.NewEgress("overlay", 1400)
	if err != nil {
		t.Fatal(err)
	}
	own := netip.MustParseAddrPort("100.64.0.1:5000")
	if err := r.SetTable(router.Table{Local: []netip.Addr{own.Addr()}, Forward: []*router.Egress{e}}); err != nil {
		t.Fatal(err)
	}
	// 6 packets for the node, 4 it forwards to the internet.
	var bufs [][]byte
	for i := range 10 {
		dst := own
		if i >= 6 {
			dst = netip.MustParseAddrPort("192.0.2.1:443")
		}
		p := packettest.UDPDatagram(netip.MustParseAddrPort("100.64.0.2:4000"), dst, make([]byte, 1000))
		bufs = append(bufs, append(make([]byte, 16), p...))
	}
	if n, err := e.Write(bufs, 16); err != nil || n != 10 {
		t.Fatalf("Write: %d, %v", n, err)
	}

	st := agent.Status{Connection: domain.ConnectionRunning,
		DataPlane: &dataplane.Status{Router: r.Counters(), Egresses: r.Egresses()}}
	out := statusProto(st, "")
	dp := out.GetDataPlane()
	if got := dp.GetCounters()["router.delivered"]; got != 10 {
		t.Errorf("router.delivered %d, want 10 packets", got)
	}
	if got := dp.GetCounters()["router.forwarded"]; got != 4 {
		t.Errorf("router.forwarded %d, want 4 packets", got)
	}
	if es := dp.GetEgresses(); len(es) != 1 || es[0].GetDelivered() != 10 {
		t.Errorf("egresses %v, want overlay with 10 delivered", es)
	}
	var text bytes.Buffer
	if err := WriteStatus(&text, out, time.Now()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text.String(), "dropped") {
		t.Errorf("delivered traffic shown as dropped:\n%s", text.String())
	}
}

// Why a worker's process ended reaches the status and the CLI as its
// code, never the error's text.
func TestWorkerLastExitReachesStatusAndCLI(t *testing.T) {
	st := agent.Status{
		Connection: domain.ConnectionServing,
		Workers: []ports.WorkerStatus{{
			Space: netmap.SpaceID{0xab}, Ready: false, Starts: 1, LastExit: string(supervisor.ExitSpawnFailed),
		}},
	}
	out := statusProto(st, "")
	if got := out.GetWorkers()[0].GetLastExit(); got != "spawn_failed" {
		t.Fatalf("last_exit %q", got)
	}
	var text bytes.Buffer
	if err := WriteStatus(&text, out, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "(spawn_failed)") {
		t.Fatalf("render missing the exit's reason:\n%s", text.String())
	}
}

// Every router, path and route table counter reaches the status under a
// name of its own, the route table's only in route-table mode.
func TestEveryCounterHasAName(t *testing.T) {
	var dp dataplane.Status
	dp.RouteTable.Enforced = true
	n := uint64(0)
	// number gives every counter, nested ones too, a value of its own.
	var number func(v reflect.Value)
	number = func(v reflect.Value) {
		for i := range v.NumField() {
			f := v.Field(i)
			if !f.CanSet() {
				continue
			}
			switch f.Kind() {
			case reflect.Uint64:
				n++
				f.SetUint(n)
			case reflect.Int:
				n++
				f.SetInt(int64(n))
			case reflect.Struct:
				number(f)
			}
		}
	}
	for _, v := range []reflect.Value{reflect.ValueOf(&dp.Router).Elem(), reflect.ValueOf(&dp.Path).Elem(), reflect.ValueOf(&dp.RouteTable).Elem()} {
		number(v)
	}
	dp.InterfaceReapplies = n + 1
	got := dataPlaneProto(&dp, 0, "").GetCounters()
	seen := map[uint64]bool{}
	for _, v := range got {
		seen[v] = true
	}
	for v := uint64(1); v <= n+1; v++ {
		if !seen[v] {
			t.Errorf("counter %d of the status has no name", v)
		}
	}
	dp.RouteTable.Enforced = false
	for name := range dataPlaneProto(&dp, 0, "").GetCounters() {
		if strings.HasPrefix(name, "route_table.") {
			t.Errorf("%s outside route-table mode", name)
		}
	}
}

// The maps a node refused reach the status and the CLI; none, no line.
func TestMapsRefusedReachStatusAndCLI(t *testing.T) {
	for _, n := range []uint64{0, 3} {
		out := statusProto(agent.Status{Connection: domain.ConnectionRunning, MapsRefused: n}, "")
		if out.GetMapsRefused() != n {
			t.Errorf("maps_refused %d, want %d", out.GetMapsRefused(), n)
		}
		var text bytes.Buffer
		if err := WriteStatus(&text, out, time.Now()); err != nil {
			t.Fatal(err)
		}
		if shown := strings.Contains(text.String(), "maps refused:"); shown != (n > 0) || (n > 0 && !strings.Contains(text.String(), "3 since")) {
			t.Errorf("%d refused:\n%s", n, text.String())
		}
	}
}

// A corrupt route record reaches the CLI with its count, whatever the
// route table holds, and the health only while routes no record names
// are left; none, no line.
func TestACorruptRecordReachesStatusAndCLI(t *testing.T) {
	for _, tc := range []struct {
		routes, corrupt, unowned int
		line                     string
		flagged                  bool
	}{
		{9, 0, 3, "", false},
		{9, 1, 0, "1 corrupt (see the log for which and why); no route left that no record names", false},
		{9, 2, 3, "2 corrupt (see the log for which and why); 3 thinkpol routes no record names (an owner already running when its record went bad still removes its own; the rest stay until reboot, unless they went with their owner's interface)", true},
		{0, 1, 1, "1 corrupt (see the log for which and why); 1 thinkpol route no record names (an owner already running when its record went bad still removes its own; otherwise it stays until reboot, unless it went with its owner's interface)", true},
	} {
		rt := dataplane.RouteTableStatus{Enforced: true, Routes: tc.routes, CorruptRecords: tc.corrupt, UnownedRoutes: tc.unowned}
		if tc.routes == 0 { // it failed before its first apply
			rt.Enforced, rt.Error = false, dataplane.RouteTableApplyFailed
		}
		out := statusProto(agent.Status{Connection: domain.ConnectionRunning, DataPlane: &dataplane.Status{RouteTable: rt}}, "")
		var text bytes.Buffer
		if err := WriteStatus(&text, out, time.Now()); err != nil {
			t.Fatal(err)
		}
		shown := strings.Contains(text.String(), "route records:")
		flagged := slices.Contains(out.GetHealth().GetProblems(), "route_records_corrupt")
		if shown != (tc.line != "") || !strings.Contains(text.String(), tc.line) || flagged != tc.flagged {
			t.Errorf("%+v:\n%s", tc, text.String())
		}
	}
}

// The kill switch's line says what it does now: not applied yet before
// the agent's first apply, not enforced after a failure, in place.
func TestKillSwitchText(t *testing.T) {
	for _, c := range []struct {
		k    domain.KillSwitchStatus
		want string
	}{
		{domain.KillSwitchStatus{On: true, Error: domain.KillSwitchNotApplied}, "on, local network off (not applied yet)"},
		{domain.KillSwitchStatus{On: true, Active: true, Error: domain.KillSwitchApplyFailed}, "on, local network off (not enforced: apply_failed, retrying)"},
		{domain.KillSwitchStatus{On: true, AllowLocalNetwork: true, Active: true, Enforced: true}, "on, local network on (in place)"},
		{domain.KillSwitchStatus{AllowLocalNetwork: true, Enforced: true, LocalNetwork: []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("fd00:1::/64")}}, "off, local network on for 192.168.1.0/24, fd00:1::/64"},
	} {
		got := KillSwitchText(statusProto(agent.Status{KillSwitch: c.k}, "").GetKillSwitch())
		if got != c.want {
			t.Errorf("%+v: %q, want %q", c.k, got, c.want)
		}
	}
}

// A node's mode reaches the status; one that runs closed off has none.
func TestTheModeReachesTheStatus(t *testing.T) {
	for mode, want := range map[domain.Mode]localapiv1.Mode{
		domain.ModeTunnel: localapiv1.Mode_MODE_TUNNEL, domain.ModeLAN: localapiv1.Mode_MODE_LAN,
	} {
		if got := statusProto(agent.Status{Mode: mode}, "").GetMode(); got != want {
			t.Errorf("mode %s: %v, want %v", mode, got, want)
		}
	}
	if got := statusProto(agent.Status{Isolation: supervisor.IsolationContainer}, "").GetMode(); got != localapiv1.Mode_MODE_UNSPECIFIED {
		t.Errorf("server: %v, want unspecified", got)
	}
}

// A neighbor's up time reaches the status as the engine's own instant
// (`up_since`), not one derived from up_for; unset while down.
func TestNeighborUpSinceReachesTheStatus(t *testing.T) {
	since := time.Date(2026, 11, 19, 10, 0, 0, 123456789, time.UTC)
	st := agent.Status{Connection: domain.ConnectionRunning, DataPlane: &dataplane.Status{
		Neighbors: []path.NeighborStatus{
			{Node: path.NodeID{1}, State: path.Up, UpFor: 3 * time.Second, UpSince: since},
			{Node: path.NodeID{2}},
		},
	}}
	out := statusProto(st, "")
	ns := out.GetDataPlane().GetNeighbors()
	if len(ns) != 2 {
		t.Fatalf("neighbors %v, want 2", ns)
	}
	if got := ns[0].GetUpSince(); got == nil || !got.AsTime().Equal(since) {
		t.Errorf("up neighbor's up_since %v, want %v", got, since)
	}
	if got := ns[1].GetUpSince(); got != nil {
		t.Errorf("down neighbor's up_since %v, want unset", got)
	}
	var b bytes.Buffer
	if err := WriteJSON(&b, out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"up_since": "2026-11-19T10:00:00.123456789Z"`, `"up_since": null`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("status -json has no %s:\n%s", want, b.String())
		}
	}
}

func TestEachStateOfALinkIsShownAsItself(t *testing.T) {
	states := []path.State{path.Down, path.Up, path.Connecting, path.NeverUsed, path.Suspended}
	shown, said := map[localapiv1.NeighborState]bool{localapiv1.NeighborState_NEIGHBOR_STATE_UNSPECIFIED: true}, map[string]bool{}
	for _, state := range states {
		out := statusProto(agent.Status{Connection: domain.ConnectionRunning, DataPlane: &dataplane.Status{
			Neighbors: []path.NeighborStatus{{State: state}},
		}}, "")
		var b strings.Builder
		if err := WriteStatus(&b, out, time.Now()); err != nil {
			t.Fatal(err)
		}
		shown[out.GetDataPlane().GetNeighbors()[0].GetState()], said[b.String()] = true, true
	}
	if len(shown) != len(states)+1 || len(said) != len(states) {
		t.Errorf("%d states are shown as %v, by %d texts", len(states), shown, len(said))
	}
}

// A link's own drops, by lane, reach its Link, a device's and a server's: the
// node's totals alone don't say which link a congested path is. A refused unsent
// bound is a node counter, and nothing dropped.
func TestLinkDropsReachTheStatus(t *testing.T) {
	for _, st := range []agent.Status{
		{Connection: domain.ConnectionRunning},
		{Isolation: supervisor.IsolationContainer, Connection: domain.ConnectionServing},
	} {
		st.DataPlane = &dataplane.Status{
			Neighbors: []path.NeighborStatus{{Node: path.NodeID{1}, Links: []path.LinkStatus{
				{Transport: "reality", QueueFull: 3, WGControlQueueFull: 5, QueueExpired: 7, Diag: map[string]string{"unsent_bound": "312500"}},
			}}},
			Path: path.Counters{UnsentBoundRefused: 2},
		}
		out := statusProto(st, "")
		dp := out.GetDataPlane()
		ls := dp.GetNeighbors()[0].GetLinks()
		if len(ls) != 1 {
			t.Fatalf("%s: links %v, want 1", st.Mode, ls)
		}
		if l := ls[0]; l.GetQueueFull() != 3 || l.GetWgControlQueueFull() != 5 || l.GetQueueExpired() != 7 || l.GetDiag()["unsent_bound"] != "312500" {
			t.Errorf("%s: queue_full %d, wg_control_queue_full %d, queue_expired %d, diag %v; want 3, 5, 7 and the bound",
				st.Mode, l.GetQueueFull(), l.GetWgControlQueueFull(), l.GetQueueExpired(), l.GetDiag())
		}
		if n := dp.GetCounters()["path.unsent_bound_refused"]; n != 2 {
			t.Errorf("%s: path.unsent_bound_refused %d, want 2", st.Mode, n)
		}
		var text bytes.Buffer
		if err := WriteStatus(&text, out, time.Now()); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text.String(), "dropped") {
			t.Errorf("%s: a refused bound shown as dropped:\n%s", st.Mode, text.String())
		}
	}
}

// Which relays answer reaches a device's status, and why a server's worker shows
// no links a server's.
func TestReachAndDataPlaneErrorReachTheStatus(t *testing.T) {
	device := statusProto(agent.Status{Connection: domain.ConnectionRunning, DataPlane: &dataplane.Status{
		Neighbors: []path.NeighborStatus{{Node: path.NodeID{1}}, {Node: path.NodeID{2}, State: path.Up}}}}, "")
	if r := device.GetReach(); r.GetEntryNodesUp() != 1 || r.GetEntryNodes() != 2 {
		t.Errorf("reach %v, want 1 of 2", r)
	}
	server := statusProto(agent.Status{Isolation: supervisor.IsolationContainer, Connection: domain.ConnectionServing, DataPlaneError: agent.DataPlaneNoAnswer}, "")
	if server.GetReach() != nil || server.GetDataPlane() != nil || server.GetDataPlaneError() != "no_answer" {
		t.Errorf("server %v", server)
	}
}

// A worker's report may hold any time; the status is still written.
func TestATimeOutOfRangeDoesNotBreakTheJSON(t *testing.T) {
	st := agent.Status{Isolation: supervisor.IsolationContainer, DataPlane: &dataplane.Status{
		Neighbors: []path.NeighborStatus{{State: path.Up, UpSince: time.Date(20000, 1, 1, 0, 0, 0, 0, time.UTC), UpFor: -1 << 63}}}}
	if err := WriteJSON(io.Discard, statusProto(st, "")); err != nil {
		t.Error(err)
	}
}

// The DNS causes reach the status, sanitized, beside dns_not_protected in
// the text and as health.dns_causes in the JSON, and diag's status; none
// while DNS is protected.
func TestDNSCausesReachStatusDiagAndCLI(t *testing.T) {
	causes := []string{`DNS set by hand on "Wi-Fi"`, "another resolver takes names under example.net (/etc/resolver)", `systemd-resolved link eth1\x1b has domain ~example.net`}
	st := agent.Status{Connection: domain.ConnectionRunning, DataPlane: &dataplane.Status{}}
	st.Names.Unprotected, st.Names.Causes = true, []string{causes[0], causes[1], "systemd-resolved link eth1\x1b has domain ~example.net"}
	out := statusProto(st, "")
	if got := out.GetHealth().GetDnsCauses(); !slices.Equal(got, causes) {
		t.Errorf("dns_causes %q, want %q", got, causes)
	}
	var text bytes.Buffer
	if err := WriteStatus(&text, out, time.Now()); err != nil {
		t.Fatal(err)
	}
	want := "degraded: dns_not_protected (" + strings.Join(causes, "; ") + ")\n"
	if !strings.Contains(text.String(), want) {
		t.Errorf("no %q in\n%s", want, text.String())
	}
	var js bytes.Buffer
	if err := WriteJSON(&js, out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(js.String(), `"dns_causes": [`) || !strings.Contains(js.String(), `DNS set by hand on \"Wi-Fi\"`) {
		t.Errorf("JSON without the causes:\n%s", js.String())
	}
	var diag bytes.Buffer
	if err := WriteDiagnostics(&diag, diagnosticsProto(agent.Diagnostics{Status: st}, time.Now(), "test")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diag.String(), `DNS set by hand on \"Wi-Fi\"`) {
		t.Errorf("diag without the causes:\n%s", diag.String())
	}

	st.Names.Unprotected = false
	if got := statusProto(st, "").GetHealth().GetDnsCauses(); len(got) != 0 {
		t.Errorf("causes while protected: %q", got)
	}
}

// What config.json doesn't allow is named beside its problem, sanitized: a
// peer's name is the map's.
func TestTheStatusNamesWhatTheConfigDoesNotAllow(t *testing.T) {
	st := agent.Status{Isolation: supervisor.IsolationContainer, Connection: domain.ConnectionServing, Rejected: []domain.Rejected{
		{What: "relay", Why: "switch_not_allowed"},
		{What: "link to evil\x1b over udp", Why: "transport_not_allowed"}, {What: "udp listener", Why: "transport_not_allowed"},
	}, Plugins: []agent.PluginStatus{{Transport: "pigeon", Down: program.Exited}, {Transport: "raven", Running: true}}}
	out := statusProto(st, "")
	var text, js bytes.Buffer
	if err := errors.Join(WriteStatus(&text, out, time.Now()), WriteJSON(&js, out)); err != nil {
		t.Fatal(err)
	}
	if want := `degraded: transport_plugin_down (pigeon: exited), switch_not_allowed (relay), transport_not_allowed (link to evil\x1b over udp; udp listener)`; !strings.Contains(text.String(), want) {
		t.Errorf("no %q in\n%s", want, text.String())
	}
	if na := out.GetHealth().GetRejected(); len(na) != 3 || na[0].GetItem() != "relay" || na[0].GetReason() != "switch_not_allowed" || !strings.Contains(js.String(), `"rejected": [`) {
		t.Errorf("rejected %v, JSON:\n%s", na, js.String())
	}
}

// A dialed neighbor's redials, each link's health as its
// transport last reported it and its transport's diagnostics reach the
// status; a link never asked has no health, one with no
// diagnostics none.
func TestRedialsHealthAndDiagReachTheStatus(t *testing.T) {
	st := agent.Status{Connection: domain.ConnectionRunning, DataPlane: &dataplane.Status{
		Neighbors: []path.NeighborStatus{{Node: path.NodeID{1}, State: path.Up, Dialed: true,
			Redials: 3,
			Links: []path.LinkStatus{
				{Transport: "reality", Dialed: true, Active: true, Up: true, HealthPulled: true, RTT: 90 * time.Millisecond, MinRTT: 80 * time.Millisecond,
					Health: transport.Report{Health: transport.Degraded, Reason: "loss"},
					Diag:   map[string]string{"resent_share": "0.053100", "unsent_bound": "312500"}},
				{Transport: "udp", Dialed: true, HealthPulled: true},
				{Transport: "reality", Up: true, Diag: map[string]string{"unsent_bound": "0"}},
			}}},
	}}
	out := statusProto(st, "")
	n := out.GetDataPlane().GetNeighbors()[0]
	if n.GetRedials() != 3 {
		t.Errorf("%d redials, want 3", n.GetRedials())
	}
	ls := n.GetLinks()
	if ls[0].GetHealth() != localapiv1.LinkHealth_LINK_HEALTH_DEGRADED || ls[0].GetHealthReason() != "loss" ||
		ls[1].GetHealth() != localapiv1.LinkHealth_LINK_HEALTH_HEALTHY || ls[2].GetHealth() != localapiv1.LinkHealth_LINK_HEALTH_UNSPECIFIED {
		t.Errorf("health %v %q, %v, %v; want degraded loss, healthy, unspecified", ls[0].GetHealth(), ls[0].GetHealthReason(), ls[1].GetHealth(), ls[2].GetHealth())
	}
	if got := ls[0].GetMinRtt().AsDuration(); got != 80*time.Millisecond {
		t.Errorf("min rtt %v, want the link's 80ms", got)
	}
	if d := ls[0].GetDiag(); d["resent_share"] != "0.053100" || d["unsent_bound"] != "312500" || len(ls[1].GetDiag()) != 0 {
		t.Errorf("diag %v and %v, want reality's two keys and none", d, ls[1].GetDiag())
	}
}

// Status names each rule that isn't applied as written, and why, unless only
// the overlay is routed: then no rule is.
func TestRulesNotAppliedReachStatus(t *testing.T) {
	st := agent.Status{Connection: domain.ConnectionRunning, DataPlane: &dataplane.Status{Rules: dataplane.RuleStatus{Skipped: []rules.Skip{
		{Origin: rules.OriginLocal, Index: 1, Reason: rules.ReasonNoChain}, {Origin: rules.OriginSpace, Reason: rules.ReasonByName},
	}}}}
	s := statusProto(st, "").GetDataPlane().GetSkipped()
	if len(s) != 2 || s[0].GetItem() != "local rule 2" || s[0].GetReason() != rules.ReasonNoChain.String() || s[1].GetItem() != "space rule 1" {
		t.Errorf("skipped %v", s)
	}
	st.Mode = domain.ModeLAN
	if s := statusProto(st, "").GetDataPlane().GetSkipped(); len(s) != 0 {
		t.Errorf("with only the overlay routed: skipped %v", s)
	}
	st.Mode = domain.ModeTunnel
	why := map[string]bool{"": true}
	for _, p := range []dataplane.SitesProblem{dataplane.SitesRefused, dataplane.SitesUnanswered} {
		st.DataPlane = &dataplane.Status{RouteTable: dataplane.RouteTableStatus{Sites: p}}
		s := statusProto(st, "")
		skipped := s.GetDataPlane().GetSkipped()
		if len(skipped) != 1 || why[skipped[0].GetReason()] || !slices.Contains(s.GetHealth().GetProblems(), "entries_skipped") {
			t.Errorf("%s: skipped %v, health %v", p, skipped, s.GetHealth())
			continue
		}
		why[skipped[0].GetReason()] = true
	}
}
