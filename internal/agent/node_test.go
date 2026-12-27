package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func testConfig(dir string) Config {
	c := located(dir)
	c.LogLevel, c.Interface = "info", "thinkpol0"
	c.Connect, c.APISocket, c.Defaults.Mode = true, "/run/thinkpol-api/api.sock", routetable.ModeTunnel
	redial := path.LossRedial{MinWait: 2 * time.Minute, MaxPerHour: 4}
	c.LinkOptions = map[string]path.LinkOptions{
		"reality": {Timing: transport.Timing{IdleCheckMin: 8 * time.Second, IdleCheckMax: 24 * time.Second}, LossRedial: redial},
		"udp":     {Timing: transport.Timing{IdleCheckMin: 5 * time.Second, IdleCheckMax: 14 * time.Second}, LossRedial: redial},
	}
	c.Allowed = everything
	return c
}

// serverConfig is testConfig for a node that runs closed off, as a's section needs once
// it asks for more than ingress.
func serverConfig(dir string) Config {
	c := testConfig(dir)
	c.Isolation = supervisor.IsolationContainer
	return c
}

// The service is installed for what config.json says, closed off or not, whatever the
// map. A space the node can't run from, no config.json or one up refuses, and container
// isolation, which no host's service manager runs a node in, are errors. Crash tracing
// (knownNotClosedOff) follows the same rule.
func TestPrepareServiceGoesByTheConfigNotTheMap(t *testing.T) {
	s := newTestSpace(t)
	const tunnel = `{"mode": "tunnel", "transports": {"udp": {}}}`
	const network = `{"mode": "lan", "transports": {"udp": {}}}`
	const server = `{"isolation": "supervisor", "relay": {}, "transports": {"udp": {}}}`
	removed := s.nodeDir(t, s.b, 1)
	writeFile(t, located(removed).MapPath(), s.buildWithout(t, 1, s.b), 0o600)
	for name, tc := range map[string]struct {
		dir       string
		closedOff bool
	}{
		"a server's map, server":       {withConfig(t, s.nodeDir(t, s.a, 1), server), true},
		"a device's map, server":       {withConfig(t, s.nodeDir(t, s.b, 1), server), true},
		"a server's map, tunnel":       {withConfig(t, s.nodeDir(t, s.a, 1), tunnel), false},
		"a server's map, network":      {withConfig(t, s.nodeDir(t, s.a, 1), network), false},
		"missing from the map, tunnel": {withConfig(t, removed, tunnel), false},
	} {
		closedOff, note, err := PrepareService(located(tc.dir), nil)
		if err != nil || closedOff != tc.closedOff || note != "" {
			t.Errorf("%s: %v, note %q, %v", name, closedOff, note, err)
		}
		if knownNotClosedOff(located(tc.dir)) == tc.closedOff {
			t.Errorf("%s: known not to run closed off: %v", name, knownNotClosedOff(located(tc.dir)))
		}
	}
	// In no space yet, a node waits for a join link, and one that runs closed off can't
	// join by one.
	for name, tc := range map[string]struct {
		file  []byte
		waits bool
	}{
		"no config.json": {nil, true},
		"tunnel":         {[]byte(tunnel), true},
		"closed off":     {[]byte(server), false},
	} {
		at := located(configDir(t, tc.file))
		at.APISocket = "api.sock"
		closedOff, note, err := PrepareService(at, nil)
		if closedOff || (err == nil) != tc.waits || (note != "") != tc.waits {
			t.Errorf("in no space, %s: %v, note %q, %v", name, closedOff, note, err)
		}
		if knownNotClosedOff(at) != tc.waits {
			t.Errorf("in no space, %s: known not to run closed off: %v", name, knownNotClosedOff(at))
		}
	}
	for name, tc := range map[string]struct{ dir, want string }{
		"a device's map, no config.json": {s.nodeDir(t, s.b, 1), "thinkpol config init"},
		"a config.json up refuses":       {withConfig(t, s.nodeDir(t, s.b, 1), `{"mode": "tunnel"}`), `key "transports": no transport listed`},
		"a container's node":             {withConfig(t, s.nodeDir(t, s.a, 1), `{"isolation": "container", "relay": {}, "transports": {"udp": {}}}`), `set "isolation": "supervisor"`},
		"a bad transport option":         {withConfig(t, s.nodeDir(t, s.b, 1), `{"mode": "tunnel", "transports": {"udp": {"options": {"mtu": 1}}}}`), `transports.udp.options.mtu`},
	} {
		if _, _, err := PrepareService(located(tc.dir), nil); !errors.As(err, new(*ConfigError)) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want a config error with %q", name, err, tc.want)
		}
		if knownNotClosedOff(located(tc.dir)) {
			t.Errorf("%s: known not to run closed off", name)
		}
	}
}

// With init's flags the service's config.json is written where there is
// none, once the node could run on it, and one that is there is left alone,
// said so.
func TestPrepareServiceWritesAMissingConfig(t *testing.T) {
	s := newTestSpace(t)
	for name, tc := range map[string]struct {
		dir       string
		args      []string
		refused   bool
		closedOff bool
		says      string // in the note, or the error
	}{
		"none, a device":             {s.nodeDir(t, s.b, 1), []string{"-mode", "lan"}, false, false, "wrote "},
		"none, a server":             {s.nodeDir(t, s.a, 1), []string{"-isolation", "supervisor", "-allow", "relay", "-transports", "udp"}, false, true, "wrote "},
		"none, a container's server": {s.nodeDir(t, s.a, 1), []string{"-isolation", "container", "-transports", "udp"}, true, false, "-isolation supervisor"},
		"none, a refused flag":       {s.nodeDir(t, s.b, 1), []string{"-mode", "tunnel", "-transports", "tls"}, true, false, `"tls"`},
		"none, in no space":          {configDir(t, nil), []string{"-mode", "tunnel"}, false, false, "in no space yet"},
	} {
		at := located(tc.dir)
		at.APISocket = "api.sock"
		closedOff, note, err := PrepareService(at, initFlags(t, nil, tc.args...))
		data, rerr := os.ReadFile(at.ConfigPath)
		if tc.refused {
			if err == nil || !strings.Contains(err.Error(), tc.says) || rerr == nil {
				t.Errorf("%s: %v, want %q; wrote %q", name, err, tc.says, data)
			}
			continue
		}
		if err != nil || closedOff != tc.closedOff || !strings.Contains(note, tc.says) || rerr != nil {
			t.Errorf("%s: %v, note %q, %v, %v", name, closedOff, note, err, rerr)
		}
		// Run again with other flags: the file is the owner's now.
		again, note, err := PrepareService(at, initFlags(t, nil, "-mode", "tunnel"))
		now, rerr := os.ReadFile(at.ConfigPath)
		if err != nil || again != tc.closedOff || !strings.Contains(note, "weren't used") || rerr != nil || !bytes.Equal(now, data) {
			t.Errorf("%s, again: %v, note %q, %v, file %q, %v", name, again, note, err, now, rerr)
		}
	}
}

// The map never says whether a node runs closed off: its config.json does.
func TestTheMapDoesntSayWhoRunsClosedOff(t *testing.T) {
	s := newTestSpace(t)
	for _, keys := range []NodeKeys{s.a, s.b} {
		for _, isolation := range []supervisor.Isolation{"", supervisor.IsolationContainer} {
			cfg := testConfig(s.nodeDir(t, keys, 1))
			cfg.Isolation = isolation
			n, err := Prepare(cfg, Logs{}, testPlatform())
			if err != nil {
				t.Fatal(err)
			}
			if n.closedOff() != (isolation != "") {
				t.Errorf("node %v with isolation %q runs closed off: %v", keys.ID, isolation, n.closedOff())
			}
		}
	}
}

func TestPrepareChecksTheConfig(t *testing.T) {
	s := newTestSpace(t)
	dir := s.nodeDir(t, s.b, 1)
	for _, tc := range []struct {
		change func(*Config)
		want   string
	}{
		{func(c *Config) { c.DataDir = "" }, "no data or cache directory"},
		{func(c *Config) { c.Service, c.APISocket = true, "" }, "set an API socket"},
		{func(c *Config) { c.Connect, c.APISocket = false, "" }, "set an API socket"},
		{func(c *Config) { c.APISocket = "api.sock" }, "absolute path"},
		{func(c *Config) { c.MapFile = filepath.Join(dir, "none") }, "none"},
	} {
		cfg := testConfig(dir)
		tc.change(&cfg)
		if _, err := Prepare(cfg, Logs{}, testPlatform()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("got %v, want an error with %q", err, tc.want)
		}
	}
}

func TestWorkerOutputKeepsLinesWhole(t *testing.T) {
	var buf bytes.Buffer
	o := &workerOutput{w: &buf}
	a, b := o.forSpace(netmap.SpaceID{1}), o.forSpace(netmap.SpaceID{2})
	var wg sync.WaitGroup
	for i, w := range []interface{ Write([]byte) (int, error) }{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 100 {
				// Each line in two writes.
				_, _ = fmt.Fprintf(w, "line %d", j)
				_, _ = fmt.Fprintf(w, " of %d\n", i)
			}
		}()
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 200 {
		t.Fatalf("%d lines", len(lines))
	}
	for _, l := range lines {
		ok := strings.HasPrefix(l, "worker space="+netmap.SpaceID{1}.String()+" line ") && strings.HasSuffix(l, " of 0") ||
			strings.HasPrefix(l, "worker space="+netmap.SpaceID{2}.String()+" line ") && strings.HasSuffix(l, " of 1")
		if !ok {
			t.Fatalf("mixed line %q", l)
		}
	}
}

// A node whose map, valid, has no section for it (it was removed while it
// was down) starts idle and runs once a map includes it again.
func TestARemovedNodeWaitsForAMapWithIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		dir := s.nodeDir(t, s.b, 1)
		writeFile(t, located(dir).MapPath(), s.buildWithout(t, 1, s.b), 0o600)
		var out bytes.Buffer
		logs, err := NewLogs("info", &out)
		if err != nil {
			t.Fatal(err)
		}
		n, err := Prepare(testConfig(dir), logs, testPlatform())
		if err != nil {
			t.Fatal(err)
		}
		if !n.State().Removed || n.closedOff() {
			t.Fatalf("removed %v, closed off %v", n.State().Removed, n.closedOff())
		}

		maps := make(chan []byte, 1)
		result := make(chan bool, 1)
		go func() { result <- n.awaitSection(context.Background(), maps) }()
		maps <- s.buildWithout(t, 1, s.b) // not newer
		maps <- s.buildWithout(t, 2, s.b) // newer, still without it
		maps <- s.build(t, 2)             // not newer than what it took
		maps <- s.build(t, 3)
		select {
		case ok := <-result:
			if !ok {
				t.Fatal("gave up")
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("still waiting:\n%s", out.String())
		}
		if m := n.member; m.Removed() || m.Map().Header().Version != 3 || m.Section().Node.ID != s.b.ID || n.closedOff() {
			t.Fatalf("removed %v, version %d, section of %v, closed off %v", m.Removed(), m.Map().Header().Version, m.Section().Node.ID, n.closedOff())
		}
		// One back-in-space line, with the map's version.
		if got := out.String(); !strings.Contains(got, "removed from space") ||
			strings.Count(got, "back in space") != 1 || !strings.Contains(got, "version=3") {
			t.Fatalf("log:\n%s", got)
		}

		// Stopping while waiting is a clean stop.
		n.member = member(t, n.state.Map, s.b, false, everything)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if n.awaitSection(ctx, maps) {
			t.Fatal("went on after the stop")
		}
	})
}

// A device waiting for a map with it takes a split tunnel as it waits: stored
// and shown, for the data plane that runs once a map has it.
func TestARemovedDeviceTakesASplitTunnel(t *testing.T) {
	s := newTestSpace(t)
	dir := s.nodeDir(t, s.b, 1)
	writeFile(t, located(dir).MapPath(), s.buildWithout(t, 1, s.b), 0o600)
	n, err := Prepare(testConfig(dir), Logs{}, testPlatform())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	maps := make(chan []byte, 1)
	result := make(chan bool, 1)
	go func() { result <- n.awaitSection(ctx, maps) }()
	if err := n.SetSplitTunnel(ctx, "domestic-direct"); err != nil {
		t.Fatal(err)
	}
	wantSplitTunnel(t, n, "domestic-direct")
	maps <- s.build(t, 2)
	if !<-result {
		t.Fatal("gave up")
	}
	if p := n.settings().Rules.SplitTunnel.String(); p != "domestic-direct" {
		t.Fatalf("the data plane starts with %q", p)
	}
}

// A server removed while it was down is a server all the same: it
// refuses a connect at once, its mode known before a map has it, and its
// one back-in-space line has its mode.
func TestARemovedServerRefusesConnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		dir := s.nodeDir(t, s.a, 1)
		writeFile(t, located(dir).MapPath(), s.buildWithout(t, 1, s.a), 0o600)
		var out bytes.Buffer
		logs, err := NewLogs("info", &out)
		if err != nil {
			t.Fatal(err)
		}
		n, err := Prepare(serverConfig(dir), logs, testPlatform())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		maps := make(chan []byte, 1)
		result := make(chan bool, 1)
		go func() { result <- n.awaitSection(ctx, maps) }()
		if err := n.Connect(ctx); !errors.Is(err, ErrClosedOff) {
			t.Fatalf("got %v, want ErrClosedOff", err)
		}
		if st := n.Status(); !st.Removed || !st.ClosedOff() {
			t.Fatalf("status %+v", st)
		}
		soon(t, func() bool { return n.Status().Connection == ConnectionRemoved })
		maps <- s.build(t, 2)
		if !<-result {
			t.Fatalf("gave up:\n%s", out.String())
		}
		if got := out.String(); strings.Count(got, "back in space") != 1 || !strings.Contains(got, "version=2") {
			t.Fatalf("log:\n%s", got)
		}
	})
}

func TestSanitizeDisarmsTerminalControls(t *testing.T) {
	for in, want := range map[string]string{
		"plain text, tabs\tand ünïcode": "plain text, tabs\tand ünïcode",
		"\x1b[2J\x1b]0;title\x07":       `\x1b[2J\x1b]0;title\x07`,
		"line\nbreak\r":                 `line\x0abreak\x0d`,
		"del\x7f bad\xff":               `del\x7f bad\xff`,
		"c1 \u009b bidi \u202e x":       `c1 \u009b bidi \u202e x`,
	} {
		if got := Sanitize(in); got != want {
			t.Errorf("Sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}
