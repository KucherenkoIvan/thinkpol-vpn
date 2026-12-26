package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const programSample = `{"mode": "tunnel", "transports": {"udp": {}, "pigeon": {
  "program": "/opt/thinkpol/pigeon", "idle_check": {"min": "20s"}, "options": {"loft": 3}}}}`

func TestATransportsProgramIsConfigured(t *testing.T) {
	c := defaultFileConfig()
	if err := decodeConfigFile([]byte(programSample), &c, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if p := c.programs(); len(p) != 1 || p["pigeon"] != "/opt/thinkpol/pigeon" {
		t.Errorf("programs %v", p)
	}
	set := map[string]bool{}
	if err := configFlags(t, "-transports", "udp").apply(&c, set); err != nil {
		t.Fatal(err)
	}
	if len(c.Transports) != 2 || c.Transports["udp"] == nil || c.Transports["pigeon"] == nil {
		t.Errorf("the flag lists the built-in ones alone, the file grants its programs: %v", c.Transports)
	}

	cfg, err := resolve(t, programSample)
	if unsupported := program.Supported(); unsupported != nil {
		if err == nil || !strings.Contains(err.Error(), unsupported.Error()) || !strings.Contains(err.Error(), "transports.pigeon.program") {
			t.Errorf("%v, want %v", err, unsupported)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Programs["pigeon"] != "/opt/thinkpol/pigeon" || string(cfg.TransportOptions["pigeon"]) != `{"loft":3}` || !slices.Contains(cfg.Allowed.Transports, "pigeon") {
		t.Errorf("%+v", cfg)
	}
	// What the file leaves to the program is asked of it later.
	if got := cfg.LinkOptions["pigeon"].Timing; got.WakeupLimit >= 0 || got.IdleCheckMin != 20*time.Second || got.IdleCheckMax != 0 {
		t.Errorf("timing %+v", got)
	}
	reg, err := Transports(TransportOptions{Options: cfg.TransportOptions})
	if err != nil {
		t.Fatal(err)
	}
	if got := reg.Names(); !slices.Equal(got, []string{"pigeon", "reality", "udp"}) {
		t.Errorf("transports %v", got)
	}
}

func TestATransportsProgramIsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ file, want string }{
		"no program":     {`{"mode": "tunnel", "transports": {"pigeon": {}}}`, `unknown key "transports.pigeon"`},
		"a built-in one": {`{"mode": "tunnel", "transports": {"udp": {"program": "/opt/x"}}}`, `key "transports.udp.program"`},
		"relative":       {`{"mode": "tunnel", "transports": {"pigeon": {"program": "pigeon"}}}`, `key "transports.pigeon.program"`},
		"not clean":      {`{"mode": "tunnel", "transports": {"pigeon": {"program": "/opt/../tmp/pigeon"}}}`, `key "transports.pigeon.program"`},
		"supervisor mode": {`{"mode": "server", "server": {"isolation": "supervisor", "relay": {}}, "transports": {"pigeon": {"program": "/opt/x"}}}`,
			`key "transports.pigeon.program"`},
	} {
		if _, err := resolve(t, tc.file); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestOnlyRunningProgramsUsersGoAroundTheTunnel(t *testing.T) {
	var let [][]uint32
	around := false // the overlay alone is routed
	users := &programUsers{let: func(u []uint32) error { let = append(let, u); return nil }, around: func() bool { return around }}
	log := slog.New(slog.DiscardHandler)
	pass := func(uid uint32, on bool) {
		t.Helper()
		if err := users.pass(t.Context(), uid, on, log); err != nil {
			t.Fatal(err)
		}
	}
	table := &wantsTable{}
	routed := func() []uint32 {
		table.mu.Lock()
		defer table.mu.Unlock()
		return table.wants[len(table.wants)-1].Users
	}
	pass(8, true)
	if len(let) != 0 {
		t.Errorf("let out %v with nothing to go around", let)
	}
	around = true // the data plane comes back routing everything
	rt := newRouteTable(table, routetable.RouteScopeAll)
	users.follow(rt, log)
	if err := rt.Enforce(context.Background(), dataplane.RouteTableWant{TUN: "tun0"}); err != nil {
		t.Fatal(err)
	}
	if got := routed(); !slices.Equal(got, []uint32{8}) {
		t.Errorf("routed at first: %v", got)
	}
	pass(7, true)
	enforced := len(table.wants)
	pass(7, true) // renewed: the firewall forgets, the route table doesn't
	if got := routed(); !slices.Equal(got, []uint32{7, 8}) || len(table.wants) != enforced {
		t.Errorf("routed %v, enforced %d times more", got, len(table.wants)-enforced)
	}
	pass(8, false)
	pass(7, false)
	if got := routed(); len(got) != 0 {
		t.Errorf("routed at last: %v", got)
	}
	if want := [][]uint32{{8}, {7, 8}, {7, 8}, {7}, {}}; !reflect.DeepEqual(let, want) {
		t.Errorf("let out %v, want %v", let, want)
	}
}

// Every program on the machine may reach what the kill switch lets out as an entry.
func TestAProgramsEndpointIsNoEntry(t *testing.T) {
	reg, err := Transports(TransportOptions{Options: map[string]json.RawMessage{"pigeon": nil}})
	if err != nil {
		t.Fatal(err)
	}
	pigeons, udp := netip.MustParseAddrPort("192.0.2.1:443"), netip.MustParseAddrPort("192.0.2.2:4500")
	got := entries(netmap.Section{Links: []netmap.Link{{Endpoints: []netmap.Endpoint{{Transport: "pigeon", Address: pigeons}, {Transport: "udp", Address: udp}}}}}, reg)
	if !slices.Equal(got, []netip.AddrPort{udp}) {
		t.Errorf("entries %v, want %v alone", got, udp)
	}
}

// The report has why a program doesn't run until it runs again.
func TestTheStatusSaysWhyAProgramDoesntRun(t *testing.T) {
	r := &report{programs: map[string]ProgramStatus{"pigeon": {Transport: "pigeon"}}}
	r.programRuns("pigeon", "3")
	for _, want := range []ProgramStatus{{Transport: "pigeon", Version: "3", Down: program.Exited}, {Transport: "pigeon", Version: "4", Running: true}} {
		if want.Running {
			r.programRuns("pigeon", "4")
		} else {
			r.programEnded("pigeon", fmt.Errorf("its program ended: %w", &program.EndError{Reason: program.Exited, Err: errors.New("exit status 3")}))
		}
		st := r.status()
		if !slices.Equal(st.Programs, []ProgramStatus{want}) {
			t.Errorf("programs %+v, want %+v", st.Programs, want)
		}
		if h := st.Health(); slices.Contains(h.Problems, ProblemTransportProgramDown) == want.Running {
			t.Errorf("%+v has health %+v", want, h)
		}
	}
}

type noSink struct{}

func (noSink) programUp(context.Context, string, program.Dial) error { return nil }
func (noSink) programDown(string, error)                             {}

// A machine in no space has its programs run only while it asks to join.
func TestAProgramNoLongerRunIsNotShownAsRunning(t *testing.T) {
	r := &report{}
	stop := runPrograms(t.Context(), map[string]string{"pigeon": "/nonexistent"}, slog.New(slog.DiscardHandler), r, nil, noSink{})
	r.programRuns("pigeon", "3")
	stop()
	if got := r.status().Programs; !slices.Equal(got, []ProgramStatus{{Transport: "pigeon"}}) {
		t.Errorf("programs %+v", got)
	}
}

func TestAMachineInNoSpaceShowsItsPrograms(t *testing.T) {
	cfg := located(configDir(t, []byte(`{"mode": "tunnel", "transports": {"udp": {}}}`)))
	if err := ApplySettings(&cfg, nil); err != nil {
		t.Fatal(err)
	}
	cfg.APISocket, cfg.Programs = "/run/none/api.sock", map[string]string{"pigeon": "/nonexistent"}
	n, err := PrepareNewcomer(cfg, Logs{}, Platform{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := n.none.report.status().Programs; !slices.Equal(got, []ProgramStatus{{Transport: "pigeon"}}) {
		t.Errorf("programs %+v", got)
	}
}
