package localapi

import (
	"bytes"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/tuntest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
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

	st := agent.Status{Mode: agent.ModeDevice, Connection: agent.Connected,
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
		Connection: agent.Serving,
		Workers: []agent.WorkerStatus{{
			Space: netmap.SpaceID{0xab}, Ready: false, Starts: 1, LastExit: supervisor.ExitSpawnFailed,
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
		out := statusProto(agent.Status{Connection: agent.Connected, MapsRefused: n}, "")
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
		out := statusProto(agent.Status{Connection: agent.Connected, DataPlane: &dataplane.Status{RouteTable: rt}}, "")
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
		k    agent.KillSwitchStatus
		want string
	}{
		{agent.KillSwitchStatus{On: true, Error: agent.KillSwitchNotApplied}, "on, allow-LAN off (not applied yet)"},
		{agent.KillSwitchStatus{On: true, Active: true, Error: agent.KillSwitchApplyFailed}, "on, allow-LAN off (not enforced: apply_failed, retrying)"},
		{agent.KillSwitchStatus{On: true, AllowLAN: true, Active: true, Enforced: true}, "on, allow-LAN on (in place)"},
		{agent.KillSwitchStatus{On: true, Error: agent.KillSwitchOverlayRoutes}, "on, allow-LAN off (not applied: this device routes the overlay alone; turn it off)"},
	} {
		got := KillSwitchText(statusProto(agent.Status{Mode: agent.ModeDevice, KillSwitch: c.k}, "").GetKillSwitch())
		if got != c.want {
			t.Errorf("%+v: %q, want %q", c.k, got, c.want)
		}
	}
}

// A device's route scope reaches the status; a server has none.
func TestTheRouteScopeReachesTheStatus(t *testing.T) {
	for scope, want := range map[routetable.RouteScope]localapiv1.RouteScope{
		routetable.RouteScopeAll: localapiv1.RouteScope_ROUTE_SCOPE_ALL, routetable.RouteScopeOverlay: localapiv1.RouteScope_ROUTE_SCOPE_OVERLAY,
	} {
		if got := statusProto(agent.Status{Mode: agent.ModeDevice, RouteScope: scope}, "").GetRouteScope(); got != want {
			t.Errorf("device, %s: %v, want %v", scope, got, want)
		}
	}
	if got := statusProto(agent.Status{Mode: agent.ModeServer}, "").GetRouteScope(); got != localapiv1.RouteScope_ROUTE_SCOPE_UNSPECIFIED {
		t.Errorf("server: %v, want unspecified", got)
	}
}

// A neighbor's up time reaches the status as the engine's own instant
// (`up_since`), not one derived from up_for; unset while down.
func TestNeighborUpSinceReachesTheStatus(t *testing.T) {
	since := time.Date(2026, 11, 19, 10, 0, 0, 123456789, time.UTC)
	st := agent.Status{Mode: agent.ModeDevice, Connection: agent.Connected, DataPlane: &dataplane.Status{
		Neighbors: []path.NeighborStatus{
			{Node: path.NodeID{1}, Up: true, UpFor: 3 * time.Second, UpSince: since},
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

// A link's own drops, by lane, reach its Link: the node's totals alone
// don't say which link a congested path is. A refused unsent bound is a
// node counter, shown as refused, not dropped.
func TestLinkDropsReachTheStatus(t *testing.T) {
	st := agent.Status{Mode: agent.ModeDevice, Connection: agent.Connected, DataPlane: &dataplane.Status{
		Neighbors: []path.NeighborStatus{{Node: path.NodeID{1}, Links: []path.LinkStatus{
			{Transport: "reality", QueueFull: 3, WGControlQueueFull: 5, QueueExpired: 7},
		}}},
		Path: path.Counters{UnsentBoundRefused: 2},
	}}
	dp := statusProto(st, "").GetDataPlane()
	ls := dp.GetNeighbors()[0].GetLinks()
	if len(ls) != 1 {
		t.Fatalf("links %v, want 1", ls)
	}
	if l := ls[0]; l.GetQueueFull() != 3 || l.GetWgControlQueueFull() != 5 || l.GetQueueExpired() != 7 {
		t.Errorf("queue_full %d, wg_control_queue_full %d, queue_expired %d; want 3, 5, 7", l.GetQueueFull(), l.GetWgControlQueueFull(), l.GetQueueExpired())
	}
	if n := dp.GetCounters()["path.unsent_bound_refused"]; n != 2 {
		t.Errorf("path.unsent_bound_refused %d, want 2", n)
	}
	var text bytes.Buffer
	if err := WriteStatus(&text, statusProto(st, ""), time.Now()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "refused:") || !strings.Contains(text.String(), "path.unsent_bound_refused 2") || strings.Contains(text.String(), "dropped:") {
		t.Errorf("a refused bound not shown as refused, or shown as dropped:\n%s", text.String())
	}
}

// The DNS causes reach the status, sanitized, beside dns_not_protected in
// the text and as health.dns_causes in the JSON, and diag's status; none
// while DNS is protected.
func TestDNSCausesReachStatusDiagAndCLI(t *testing.T) {
	causes := []string{`DNS set by hand on "Wi-Fi"`, "another resolver takes names under example.net (/etc/resolver)", `systemd-resolved link eth1\x1b has domain ~example.net`}
	st := agent.Status{Connection: agent.Connected, DataPlane: &dataplane.Status{}, DNSUnprotected: true,
		DNSCauses: []string{causes[0], causes[1], "systemd-resolved link eth1\x1b has domain ~example.net"}}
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

	st.DNSUnprotected = false
	if got := statusProto(st, "").GetHealth().GetDnsCauses(); len(got) != 0 {
		t.Errorf("causes while protected: %q", got)
	}
}

// The Connect refusal's causes leave the service sanitized, as the
// status's do: a service name may hold anything.
func TestTheDNSRefusalsCausesAreSanitized(t *testing.T) {
	got := dnsUnprotected([]string{`DNS set by hand on "Wi-Fi"`, "DNS set by hand on \"Evil\x1b[2J\""})
	want := ErrDNSUnprotected.withDetail(`DNS set by hand on "Wi-Fi"; DNS set by hand on "Evil\x1b[2J"`)
	if got != want {
		t.Errorf("refusal %q, want %q", got.Code(), want.Code())
	}
}

// A dialed neighbor's loss-driven redials, each link's health as its
// transport last reported it and its transport's diagnostics reach the
// status and the CLI; a link never asked has no health, one with no
// diagnostics none.
func TestRedialsHealthAndDiagReachStatusAndCLI(t *testing.T) {
	st := agent.Status{Mode: agent.ModeDevice, Connection: agent.Connected, DataPlane: &dataplane.Status{
		Neighbors: []path.NeighborStatus{{Node: path.NodeID{1}, Up: true, Dialed: true,
			Redials: path.RedialCounts{Tried: 3, Moved: 1, Kept: 2},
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
	if n.GetRedialsTried() != 3 || n.GetRedialsMoved() != 1 || n.GetRedialsKept() != 2 {
		t.Errorf("redials tried %d, moved %d, kept %d; want 3, 1, 2", n.GetRedialsTried(), n.GetRedialsMoved(), n.GetRedialsKept())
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
	var text bytes.Buffer
	if err := WriteStatus(&text, out, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"reality (dialed active up degraded: loss; resent_share=0.053100 unsent_bound=312500)", "udp (dialed healthy)",
		"reality (up; unsent_bound=0)", "redialed on loss 3 (moved 1, kept 2)"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("status text has no %q:\n%s", want, text.String())
		}
	}
}

// The route table's line splits its re-applies by trigger and lists the
// routing events behind them, each only where nonzero; with none, the
// line is as it was.
func TestTheRouteTableLineSaysWhatTriggeredItsReapplies(t *testing.T) {
	for _, tc := range []struct {
		rt   dataplane.RouteTableStatus
		want []string
		not  []string
	}{
		{
			rt: dataplane.RouteTableStatus{
				Enforced: true, Routes: 16, Reapplies: 9,
				ReappliesBy: dataplane.RouteTableTriggers{Change: 6, Backstop: 2, Resume: 1},
				Events:      dataplane.RouteTableEvents{Links: 40, Routes: 12, OwnRoutes: 3, Lost: 1},
			},
			want: []string{
				"16 routes, re-applied 9 times (change 6, backstop 2, resume 1)\n",
				"routing events seen: links 40, routes 12, own_routes 3, lost 1\n",
			},
		},
		{
			rt:   dataplane.RouteTableStatus{Enforced: true, Routes: 4, Reapplies: 3, ReappliesBy: dataplane.RouteTableTriggers{Retry: 2, Guard: 1}, Events: dataplane.RouteTableEvents{Addresses: 5, Rules: 2}},
			want: []string{"4 routes, re-applied 3 times (retry 2, guard 1)\n", "routing events seen: addresses 5, rules 2\n"},
		},
		{
			rt:   dataplane.RouteTableStatus{Enforced: true, Routes: 4},
			want: []string{"4 routes, re-applied 0 times\n"},
			not:  []string{"routing events", "times ("},
		},
	} {
		out := statusProto(agent.Status{Connection: agent.Connected, DataPlane: &dataplane.Status{RouteTable: tc.rt}}, "")
		var text bytes.Buffer
		if err := WriteStatus(&text, out, time.Now()); err != nil {
			t.Fatal(err)
		}
		for _, w := range tc.want {
			if !strings.Contains(text.String(), w) {
				t.Errorf("%+v: no %q in\n%s", tc.rt, w, text.String())
			}
		}
		for _, n := range tc.not {
			if strings.Contains(text.String(), n) {
				t.Errorf("%+v: %q in\n%s", tc.rt, n, text.String())
			}
		}
	}
}

// Status names the rule that isn't applied as written, and why; a name rule
// that only the route table leaves to DNS isn't one.
func TestRulesNotAppliedReachStatusAndCLI(t *testing.T) {
	st := agent.Status{Mode: agent.ModeDevice, Connection: agent.Connected, DataPlane: &dataplane.Status{Rules: dataplane.RuleStatus{Skipped: []rules.Skip{
		{Origin: rules.OriginLocal, Index: 1, Reason: rules.ReasonNoChain}, {Origin: rules.OriginSpace, Reason: rules.ReasonByName},
	}}}}
	out := statusProto(st, "")
	if s := out.GetDataPlane().GetSkipped(); len(s) != 1 || s[0].GetItem() != "local rule 2" || s[0].GetReason() != rules.ReasonNoChain.String() {
		t.Fatalf("skipped %v", s)
	}
	var text bytes.Buffer
	if err := WriteStatus(&text, out, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "local rule 2:") {
		t.Errorf("the CLI doesn't name the rule:\n%s", text.String())
	}
}
