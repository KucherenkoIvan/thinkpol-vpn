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

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func testConfig(dir string) Config {
	c := located(dir)
	c.Mode, c.LogLevel, c.Interface = ModeDevice, "info", "thinkpol0"
	c.Connect, c.APISocket, c.Defaults.RouteScope = true, "/run/thinkpol-api/api.sock", routetable.RouteScopeAll
	redial := path.LossRedial{MinWait: 2 * time.Minute, MaxPerHour: 4}
	c.LinkOptions = map[string]path.LinkOptions{
		"reality": {Timing: transport.Timing{IdleCheckMin: 8 * time.Second, IdleCheckMax: 24 * time.Second}, LossRedial: redial},
		"udp":     {Timing: transport.Timing{IdleCheckMin: 5 * time.Second, IdleCheckMax: 14 * time.Second}, LossRedial: redial},
	}
	c.Allowed = everything
	return c
}

// serverConfig is testConfig for a server: a's section runs in server
// mode only when told to.
func serverConfig(dir string) Config {
	c := testConfig(dir)
	c.Mode = ModeServer
	return c
}

// The service is installed for config.json's mode, tunnel and network a
// device's, whatever the map. A space the node can't run from, no
// config.json or one up refuses, and one of a server isolated by a
// container, which no host's service manager runs it in, are errors. Crash
// tracing (knownDevice) follows the same rule.
func TestPrepareServiceGivesTheNodesMode(t *testing.T) {
	s := newTestSpace(t)
	const tunnel = `{"mode": "tunnel", "transports": {"udp": {}}}`
	const network = `{"mode": "network", "transports": {"udp": {}}}`
	const server = `{"mode": "server", "server": {"isolation": "supervisor", "relay": {}}, "transports": {"udp": {}}}`
	removed := s.nodeDir(t, s.b, 1)
	writeFile(t, located(removed).MapPath(), s.buildWithout(t, 1, s.b), 0o600)
	for name, tc := range map[string]struct {
		dir  string
		mode Mode
	}{
		"a server's map, server":       {withConfig(t, s.nodeDir(t, s.a, 1), server), ModeServer},
		"a device's map, server":       {withConfig(t, s.nodeDir(t, s.b, 1), server), ModeServer},
		"a server's map, tunnel":       {withConfig(t, s.nodeDir(t, s.a, 1), tunnel), ModeDevice},
		"a server's map, network":      {withConfig(t, s.nodeDir(t, s.a, 1), network), ModeDevice},
		"missing from the map, tunnel": {withConfig(t, removed, tunnel), ModeDevice},
	} {
		mode, note, err := PrepareService(located(tc.dir), nil)
		if err != nil || mode != tc.mode || note != "" {
			t.Errorf("%s: %q, note %q, %v", name, mode, note, err)
		}
		if knownDevice(located(tc.dir)) != (tc.mode == ModeDevice) {
			t.Errorf("%s: known to be a device: %v", name, knownDevice(located(tc.dir)))
		}
	}
	// In no space yet, a device waits for a link and is a device already. A
	// server can't join by one.
	for name, tc := range map[string]struct {
		file []byte
		mode Mode // "": an error
	}{
		"no config.json": {nil, ModeDevice},
		"tunnel":         {[]byte(tunnel), ModeDevice},
		"server":         {[]byte(server), ""},
	} {
		at := located(configDir(t, tc.file))
		at.APISocket = "api.sock"
		mode, note, err := PrepareService(at, nil)
		if mode != tc.mode || (err == nil) != (tc.mode != "") || (note != "") != (tc.mode != "") {
			t.Errorf("in no space, %s: %q, note %q, %v", name, mode, note, err)
		}
		if knownDevice(at) != (tc.mode == ModeDevice) {
			t.Errorf("in no space, %s: known to be a device: %v", name, knownDevice(at))
		}
	}
	for name, tc := range map[string]struct{ dir, want string }{
		"a device's map, no config.json": {s.nodeDir(t, s.b, 1), "thinkpol config init"},
		"a config.json up refuses":       {withConfig(t, s.nodeDir(t, s.b, 1), `{"mode": "tunnel"}`), `key "transports": no transport listed`},
		"a container's server":           {withConfig(t, s.nodeDir(t, s.a, 1), `{"mode": "server", "server": {"relay": {}}, "transports": {"udp": {}}}`), `set "server": {"isolation": "supervisor"}`},
		"a bad transport option":         {withConfig(t, s.nodeDir(t, s.b, 1), `{"mode": "tunnel", "transports": {"udp": {"options": {"mtu": 1}}}}`), `transports.udp.options.mtu`},
	} {
		if _, _, err := PrepareService(located(tc.dir), nil); !errors.As(err, new(*ConfigError)) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want a config error with %q", name, err, tc.want)
		}
		if knownDevice(located(tc.dir)) {
			t.Errorf("%s: known to be a device", name)
		}
	}
}

// With init's flags the service's config.json is written where there is
// none, once the node could run on it, and one that is there is left alone,
// said so.
func TestPrepareServiceWritesAMissingConfig(t *testing.T) {
	s := newTestSpace(t)
	for name, tc := range map[string]struct {
		dir  string
		args []string
		mode Mode   // "": an error
		says string // in the note, or the error
	}{
		"none, a device":             {s.nodeDir(t, s.b, 1), []string{"-mode", "network"}, ModeDevice, "wrote "},
		"none, a server":             {s.nodeDir(t, s.a, 1), []string{"-mode", "server", "-roles", "relay", "-transports", "udp", "-isolation", "supervisor"}, ModeServer, "wrote "},
		"none, a container's server": {s.nodeDir(t, s.a, 1), []string{"-mode", "server", "-roles", "relay", "-transports", "udp"}, "", "-isolation supervisor"},
		"none, a refused flag":       {s.nodeDir(t, s.b, 1), []string{"-mode", "tunnel", "-transports", "tls"}, "", `"tls"`},
		"none, in no space":          {configDir(t, nil), []string{"-mode", "tunnel"}, ModeDevice, "in no space yet"},
	} {
		at := located(tc.dir)
		at.APISocket = "api.sock"
		mode, note, err := PrepareService(at, initFlags(t, nil, tc.args...))
		data, rerr := os.ReadFile(at.ConfigPath)
		if tc.mode == "" {
			if err == nil || !strings.Contains(err.Error(), tc.says) || rerr == nil {
				t.Errorf("%s: %v, want %q; wrote %q", name, err, tc.says, data)
			}
			continue
		}
		if err != nil || mode != tc.mode || !strings.Contains(note, tc.says) || rerr != nil {
			t.Errorf("%s: %q, note %q, %v, %v", name, mode, note, err, rerr)
		}
		// Run again with other flags: the file is the operator's now.
		again, note, err := PrepareService(at, initFlags(t, nil, "-mode", "tunnel"))
		now, rerr := os.ReadFile(at.ConfigPath)
		if err != nil || again != tc.mode || !strings.Contains(note, "weren't used") || rerr != nil || !bytes.Equal(now, data) {
			t.Errorf("%s, again: %q, note %q, %v, file %q, %v", name, again, note, err, now, rerr)
		}
	}
}

// The mode is the node's own: its kind in the map never picks it.
func TestTheModeIsTheNodesNotTheMaps(t *testing.T) {
	s := newTestSpace(t)
	var out bytes.Buffer
	logs, err := NewLogs("info", &out)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		keys NodeKeys
		mode Mode
		want Mode
	}{
		{s.a, ModeDevice, ModeDevice},
		{s.b, ModeDevice, ModeDevice},
		{s.a, ModeServer, ModeServer},
		{s.b, ModeServer, ModeServer},
	} {
		cfg := testConfig(s.nodeDir(t, tc.keys, 1))
		cfg.Mode = tc.mode
		n, err := Prepare(cfg, logs, testPlatform())
		if err != nil {
			t.Fatal(err)
		}
		if n.Mode() != tc.want {
			t.Errorf("node %v in mode %s runs as %s, want %s", tc.keys.ID, tc.mode, n.Mode(), tc.want)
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
		{func(c *Config) { c.Mode = "client" }, `mode "client"`},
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
		if !n.State().Removed || n.Mode() != ModeDevice {
			t.Fatalf("removed %v, mode %s", n.State().Removed, n.Mode())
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
		if st := n.State(); st.Removed || st.Map.Header().Version != 3 || st.Section.Node.ID != s.b.ID || n.Mode() != ModeDevice {
			t.Fatalf("removed %v, version %d, section of %v, mode %s", st.Removed, st.Map.Header().Version, st.Section.Node.ID, n.Mode())
		}
		// One back-in-space line, saying which mode the node came back as.
		if got := out.String(); !strings.Contains(got, "removed from space") ||
			strings.Count(got, "back in space") != 1 || !strings.Contains(got, "version=3 mode=device") {
			t.Fatalf("log:\n%s", got)
		}

		// Stopping while waiting is a clean stop.
		n.state.Removed = true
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
		if err := n.Connect(ctx); !errors.Is(err, ErrServerMode) {
			t.Fatalf("got %v, want ErrServerMode", err)
		}
		if st := n.Status(); !st.Removed || st.Mode != ModeServer {
			t.Fatalf("status %+v", st)
		}
		soon(t, func() bool { return n.Status().Tunnel == TunnelRemoved })
		maps <- s.build(t, 2)
		if !<-result {
			t.Fatalf("gave up:\n%s", out.String())
		}
		if got := out.String(); strings.Count(got, "back in space") != 1 || !strings.Contains(got, "version=2 mode=server") {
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
