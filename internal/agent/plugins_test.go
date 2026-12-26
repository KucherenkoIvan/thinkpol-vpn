package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
	"github.com/KucherenkoIvan/thinkpol-vpn/transportplugin"
)

// testPlugin is this test binary where a trial starts it (TestMain).
type testPlugin struct {
	pluginv1.UnimplementedTransportServiceServer
}

func (testPlugin) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: "pigeon", Version: "7"}, nil
}

func servedAsPlugin() bool {
	if os.Getenv(transportplugin.Handshake.MagicCookieKey) == "" {
		return false
	}
	transportplugin.Serve(testPlugin{})
	return true
}

func TestSettingAKeyLeavesTheRestAsItWas(t *testing.T) {
	const obj = `{"b": {"y": 1, "x": "<&>"}, "a": [1.50, null], "c": 1e3}`
	for _, tc := range []struct{ key, value, want string }{
		{"a", `{}`, `{"b":{"y": 1, "x": "<&>"},"a":{},"c":1e3}`},
		{"d", `2`, `{"b":{"y": 1, "x": "<&>"},"a":[1.50, null],"c":1e3,"d":2}`},
		{"b", ``, `{"a":[1.50, null],"c":1e3}`},
		{"d", ``, `{"b":{"y": 1, "x": "<&>"},"a":[1.50, null],"c":1e3}`},
	} {
		var value json.RawMessage
		if tc.value != "" {
			value = json.RawMessage(tc.value)
		}
		if got, err := setKey([]byte(obj), tc.key, value); err != nil || string(got) != tc.want {
			t.Errorf("%s to %q: %s (%v), want %s", tc.key, tc.value, got, err, tc.want)
		}
	}
}

// pluginHost is a machine with config as its ConfigFile.
type pluginHost struct {
	*testing.T
	Plugins
	self string
}

func newPluginHost(t *testing.T, config string) pluginHost {
	t.Helper()
	if err := program.Supported(); err != nil {
		t.Skip(err)
	}
	runs, err := os.MkdirTemp("", "tp") // t.TempDir's paths are too long for a socket's
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runs) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := trusteddirtest.TempDir(t)
	h := pluginHost{t, Plugins{ConfigPath: filepath.Join(dir, ConfigFile), Dir: filepath.Join(dir, "data", PluginDir), RunDir: runs}, self}
	h.file(h.ConfigPath, config)
	return h
}

func (h pluginHost) file(path, content string) string {
	h.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		h.Fatal(err)
	}
	return path
}

func (h pluginHost) read(path string) []byte {
	h.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		h.Fatal(err)
	}
	return b
}

func (h pluginHost) configIs(want string) {
	h.Helper()
	compact := func(b []byte) string {
		var out bytes.Buffer
		if err := json.Compact(&out, b); err != nil {
			h.Fatal(err)
		}
		return out.String()
	}
	if got, want := compact(h.read(h.ConfigPath)), compact([]byte(want)); got != want {
		h.Errorf("config %s\nwant %s", got, want)
	}
}

func (h pluginHost) programs() []string {
	h.Helper()
	entries, err := os.ReadDir(h.Dir)
	if err != nil {
		h.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if e.Name() != pluginLock {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestAPluginIsAddedReplacedAndRemoved(t *testing.T) {
	h := newPluginHost(t, `{"transports": {"udp": {"redial": "off"}}, "mode": "tunnel", "log_level": "debug"}`)
	name, about, err := h.Add(t.Context(), h.self, "", []byte(`{"key": "<secret>"}`))
	if err != nil {
		t.Fatal(err)
	}
	if name != "pigeon" || about.GetVersion() != "7" {
		t.Errorf("added %s, %v", name, about)
	}
	path := filepath.Join(h.Dir, "pigeon")
	entry := `{"program": "` + path + `", "options": {"key":"<secret>"}}`
	h.configIs(`{"transports": {"udp": {"redial": "off"}, "pigeon": ` + entry + `}, "mode": "tunnel", "log_level": "debug"}`)
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("%v, %v", fi, err)
	}

	newer := h.file(filepath.Join(t.TempDir(), "newer"), "#!/bin/sh\nexec "+h.self+"\n") // not executable, like a download
	if _, _, err := h.Add(t.Context(), newer, "", nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(h.read(path), h.read(newer)) {
		t.Error("the older program is still there")
	}
	if _, _, err := h.Add(t.Context(), h.self, "raven", nil); err != nil {
		t.Fatal(err)
	}
	h.configIs(`{"transports": {"udp": {"redial": "off"}, "pigeon": ` + entry + `, "raven": {"program": "` + filepath.Join(h.Dir, "raven") + `"}}, "mode": "tunnel", "log_level": "debug"}`)

	before := string(h.read(h.ConfigPath))
	if _, err := h.Remove("pigeon", func() bool { return false }); err == nil {
		t.Error("removed against the answer")
	}
	h.configIs(before)
	if kept, err := h.Remove("pigeon", func() bool { return true }); err != nil || kept != "" {
		t.Errorf("%q, %v", kept, err)
	}
	h.configIs(`{"transports": {"udp": {"redial": "off"}, "raven": {"program": "` + filepath.Join(h.Dir, "raven") + `"}}, "mode": "tunnel", "log_level": "debug"}`)
	if got := h.programs(); !slices.Equal(got, []string{"raven"}) {
		t.Errorf("programs %v", got)
	}
}

func TestAPluginThatCantBeAddedChangesNothing(t *testing.T) {
	const device = `{"mode": "tunnel", "transports": {"udp": {}}}`
	for name, tc := range map[string]struct {
		config, program, as, options string
	}{
		"not a plugin":     {config: device, program: "#!/bin/sh\necho no\n"},
		"not a program":    {config: device, program: "text"},
		"a built-in name":  {config: device, as: "udp"},
		"a path":           {config: device, as: "../../pigeon"},
		"options no JSON":  {config: device, options: `{"key": `},
		"options no {}":    {config: device, options: `[1]`},
		"supervisor mode":  {config: `{"mode": "server", "server": {"isolation": "supervisor", "relay": {}}, "transports": {"udp": {}}}`},
		"a config refused": {config: `{"mode": "tunnel", "transports": {"udp": {}}, "colour": "red"}`},
	} {
		t.Run(name, func(t *testing.T) {
			h := newPluginHost(t, tc.config)
			file := h.self
			if tc.program != "" {
				file = h.file(filepath.Join(t.TempDir(), "file"), tc.program)
			}
			var options []byte
			if tc.options != "" {
				options = []byte(tc.options)
			}
			_, _, err := h.Add(t.Context(), file, tc.as, options)
			if err == nil {
				t.Error("added")
			}
			t.Log(err)
			h.configIs(tc.config)
			if got := h.programs(); len(got) != 0 {
				t.Errorf("left %v", got)
			}
		})
	}
}

func TestAPluginOfTheOperatorsOwnKeepsItsFile(t *testing.T) {
	h := newPluginHost(t, `{"mode": "tunnel", "transports": {"udp": {}, "pigeon": {"program": "/opt/pigeon"}}}`)
	if kept, err := h.Remove("pigeon", func() bool { return true }); err != nil || kept != "/opt/pigeon" {
		t.Errorf("%q, %v", kept, err)
	}
	h.configIs(`{"mode": "tunnel", "transports": {"udp": {}}}`)
}

// A node without a transport wouldn't start.
func TestTheOnlyTransportStays(t *testing.T) {
	h := newPluginHost(t, `{"mode": "tunnel", "transports": {}}`)
	if _, _, err := h.Add(t.Context(), h.self, "", nil); err != nil {
		t.Fatal(err)
	}
	before := string(h.read(h.ConfigPath))
	if _, err := h.Remove("pigeon", func() bool { return true }); err == nil {
		t.Error("removed")
	}
	h.configIs(before)
	if got := h.programs(); !slices.Equal(got, []string{"pigeon"}) {
		t.Errorf("programs %v", got)
	}
}
