package agent

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
)

// withOverlayRoutes runs device b with the node's routes "overlay", on
// table.
func withOverlayRoutes(table *wantsTable) deviceOpt {
	return deviceOpt{prepare: func(c *Config, p *Platform) {
		c.Routes = RoutesOverlay
		p.NewRouteTable = func(*slog.Logger, routetable.Guard) (RouteEnforcer, error) { return table, nil }
	}}
}

// A device that routes the overlay alone: its route table takes every
// Want overlay-only, the overlay works, no kill switch goes in (a crashed
// run's is removed, the crash posture holds nothing), a stored "on" is
// reported as not applied, the rule preset raises no problem, and the
// status and the log say what the mode leaves out.
func TestADeviceWithOverlayRoutes(t *testing.T) {
	s := newTestSpace(t)
	_, reg := memoryRegistry(t)
	startNode(t, reg, s.a, s.verified(t, 1))
	host := &memKillSwitches{}
	host.put(&firewall.KillSwitchRules{TUN: "thinkpol0", Mark: routetable.Mark, Allow: mustSet(t, "192.0.2.0/24")})
	table := &wantsTable{}
	b := startDevice(t, s, reg, true, withKillSwitch(host, func(c *Config) { c.KillSwitch = true }),
		withPreset(rules.PresetEverything), withOverlayRoutes(table))
	st := b.connection(t, Connected)
	a4, _ := overlay(1)
	b4, _ := overlay(2)
	b.ping(t, b4, a4)

	table.mu.Lock()
	wants := slices.Clone(table.wants)
	table.mu.Unlock()
	if len(wants) == 0 {
		t.Fatal("the route table was never given a Want")
	}
	for _, w := range wants {
		if !w.OverlayOnly {
			t.Errorf("a Want not overlay-only: %+v", w)
		}
	}
	inPlace(t, host, "none")
	st = b.node.Status()
	if k := st.KillSwitch; !k.On || k.Active || k.Enforced || k.Error != KillSwitchOverlayRoutes {
		t.Errorf("kill switch %+v, want on, not active, not applied (overlay_routes)", k)
	}
	if st.Routes != RoutesOverlay {
		t.Errorf("routes %q", st.Routes)
	}
	h := st.Health()
	if !slices.Contains(h.Problems, ProblemKillSwitch) {
		t.Errorf("health %+v: a stored kill switch not applied isn't reported", h)
	}
	for _, p := range []Problem{ProblemPresetUnavailable, ProblemPresetNotEnforced, ProblemPresetIncomplete} {
		if slices.Contains(h.Problems, p) {
			t.Errorf("health %+v: the preset's %s, which routes nothing here", h, p)
		}
	}
	if n := strings.Count(b.log.String(), "routes: overlay only"); n != 1 {
		t.Errorf("the start says overlay only %d times, want once:\n%s", n, b.log)
	}

	// Turning it on is refused, and nothing is stored; off is taken, and
	// clears the report.
	ctx := context.Background()
	if err := b.node.SetKillSwitch(ctx, true); !errors.Is(err, ErrKillSwitchOverlayRoutes) {
		t.Errorf("SetKillSwitch(on): %v, want ErrKillSwitchOverlayRoutes", err)
	}
	if _, err := os.Stat(filepath.Join(b.node.cfg.StateDir, DeviceFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused toggle wrote the device file: %v", err)
	}
	if err := b.node.SetKillSwitch(ctx, false); err != nil {
		t.Fatalf("SetKillSwitch(off): %v", err)
	}
	if k := b.node.Status().KillSwitch; k.On || k.Error != "" || !k.Enforced {
		t.Errorf("after off: %+v", k)
	}
	if host.rules() != nil || host.count() != 0 {
		t.Errorf("the kill switch was applied %d times, holds %+v", host.count(), host.rules())
	}
	// A disconnect leaves no kill switch either.
	if err := b.node.Disconnect(ctx); err != nil {
		t.Fatal(err)
	}
	if host.rules() != nil {
		t.Errorf("after a disconnect: %+v", host.rules())
	}
}

// Before the node acts, the stored "on" already reads as never applied
// here, not as pending.
func TestAnOverlayOnlyDevicesKillSwitchReadsNotAppliedFromTheStart(t *testing.T) {
	s := newTestSpace(t)
	cfg := testConfig(s.stateDir(t, s.b, 1))
	cfg.Routes, cfg.KillSwitch = RoutesOverlay, true
	n, err := Prepare(cfg, Logs{}, testPlatform())
	if err != nil {
		t.Fatal(err)
	}
	if k := n.Status().KillSwitch; k.Error != KillSwitchOverlayRoutes {
		t.Errorf("kill switch %+v, want overlay_routes", k)
	}
	cfg.KillSwitch = false
	if n, err = Prepare(cfg, Logs{}, testPlatform()); err != nil {
		t.Fatal(err)
	}
	if k := n.Status().KillSwitch; k.Error != KillSwitchNotApplied {
		t.Errorf("kill switch off: %+v, want not_applied", k)
	}
}

// The direct upstreams' sockets are marked (Linux) or bound (macOS) past
// the route table, but not with overlay-only routes, which leave them to
// the OS's routing.
func TestUpstreamSocketsFollowTheRoutes(t *testing.T) {
	if (&DataPlane{RouteTable: true}).upstreamControl() == nil && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
		t.Error("route table, all routes: the upstreams' sockets get no Control")
	}
	for name, dp := range map[string]*DataPlane{"overlay only": {RouteTable: true, OverlayOnly: true}, "no route table": {}} {
		if dp.upstreamControl() != nil {
			t.Errorf("%s: the upstreams' sockets get a Control", name)
		}
	}
}

// With overlay-only routes the rule preset routes nothing: its problems
// aren't the device's. With all routes they are.
func TestThePresetsProblemsWaitForAllRoutes(t *testing.T) {
	st := Status{Mode: ModeDevice, Connection: Connected, DataPlane: &dataplane.Status{},
		RulePreset: "everything", PresetUnavailable: true, RulesIncomplete: true}
	presetProblems := []Problem{ProblemPresetUnavailable, ProblemPresetNotEnforced, ProblemPresetIncomplete}
	st.Routes = RoutesAll
	if h := st.Health(); !slices.ContainsFunc(presetProblems, func(p Problem) bool { return slices.Contains(h.Problems, p) }) {
		t.Fatalf("all routes: %+v, want the preset's problems", h)
	}
	for _, p := range presetProblems {
		st := st
		st.Routes = RoutesOverlay
		st.PresetUnavailable, st.RulesIncomplete = p == ProblemPresetUnavailable, p == ProblemPresetIncomplete
		st.RulesEnforced = p != ProblemPresetNotEnforced
		if h := st.Health(); slices.Contains(h.Problems, p) {
			t.Errorf("overlay only: %+v raises %s", h, p)
		}
	}
}
