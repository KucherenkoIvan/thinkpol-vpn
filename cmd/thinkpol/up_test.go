package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// at locates the node m0Node laid out under dir.
func at(dir string, args ...string) []string {
	return append([]string{"-config", configPath(dir), "-data", dir + "/data", "-cache", dir + "/cache"}, args...)
}

func configPath(dir string) string { return filepath.Join(dir, "etc", agent.ConfigFile) }
func mapPath(dir string) string {
	return filepath.Join(dir, "data", agent.SpaceDir, agent.MapFileName)
}

// adminBinary is tpol-admin: the lab's, or the one lab/tools pins, which go
// builds once and keeps in its cache.
var adminBinary = sync.OnceValues(func() (string, error) {
	if path, err := exec.LookPath("tpol-admin"); err == nil && os.Getenv("THINKPOL_LAB") == "1" {
		return path, nil
	}
	cmd := exec.Command("go", "-C", "../../lab/tools", "tool", "-n", "tpol-admin")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
})

func runAdmin(t *testing.T, args ...string) {
	t.Helper()
	path, err := adminBinary()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(path, args...).CombinedOutput(); err != nil {
		t.Fatalf("tpol-admin %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// m0Node makes the lab's M0 keys and map and lays out node's space under dir: its
// own key, the space's trust, the map.
func m0Node(t *testing.T, node string) (dir, keys string) {
	t.Helper()
	dir = trusteddirtest.TempDir(t)
	keys, mapFile := filepath.Join(dir, "keys"), filepath.Join(dir, "map.bin")
	t.Setenv("SERVER_1_IPV4", "192.0.2.10")
	t.Setenv("SERVER_1_IPV6", "2001:db8::10")
	// go test caches a pass by the files the test itself opens.
	readTestFile(t, "../../lab/tools/go.mod")
	readTestFile(t, "../../lab/maps/m0.yaml")
	runAdmin(t, "space", "keygen", "-out", keys)
	mustRunCLI(t, "keygen", "-out", keys, "server-1", "device-a", "device-b")
	runAdmin(t, "map", "build", "-keys", keys, "-out", mapFile, "../../lab/maps/m0.yaml")
	space := filepath.Dir(mapPath(dir))
	if err := os.MkdirAll(space, 0o700); err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{
		filepath.Join(keys, node+".key"): agent.NodeKeyFile,
		filepath.Join(keys, "space.pub"): agent.TrustFile,
		mapFile:                          agent.MapFileName,
	} {
		if err := os.WriteFile(filepath.Join(space, to), readTestFile(t, from), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, keys
}

// `thinkpol up` reads what `keygen` and `tpol-admin map build` write, and
// runs each node in its own mode: with -no-config and no -mode, a
// device, even the node the map makes a server.
func TestUpRunsANodeAsADeviceUnlessToldOtherwise(t *testing.T) {
	for _, tc := range []struct {
		name, node, file string
		args             []string
		want             agent.Mode
	}{
		{"a server, no mode", "server-1", "", []string{"-no-config"}, agent.ModeDevice},
		{"a device, no mode", "device-a", "", []string{"-no-config"}, agent.ModeDevice},
		{"a device by its config.json", "device-a", deviceSampleConfig, nil, agent.ModeDevice},
		{"a server by its config.json", "server-1", serverSampleConfig, nil, agent.ModeServer},
		{"a server by its flags", "server-1", "", []string{"-no-config", "-mode", "server", "-server.roles", "relay", "-transports", "udp"}, agent.ModeServer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node, _ := m0Node(t, tc.node)
			if tc.file != "" {
				writeConfigFile(t, node, tc.file)
			}
			cfg, err := upConfig("up", env{}, at(node, append([]string{"-api-socket", ""}, tc.args...)...))
			if err != nil {
				t.Fatal(err)
			}
			n, err := agent.Prepare(cfg, agent.Logs{}, platform())
			if err != nil {
				t.Fatal(err)
			}
			if n.Mode() != tc.want {
				t.Errorf("runs in %s mode, want %s", n.Mode(), tc.want)
			}
		})
	}
}

func TestUpRefusesAnInvalidMap(t *testing.T) {
	node, keys := m0Node(t, "device-a")
	path := mapPath(node)
	env := readTestFile(t, path)
	env[len(env)/2] ^= 1
	if err := os.WriteFile(path, env, 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runCLI(t, append([]string{"up"}, at(node, "-no-config")...)...)
	if code != 1 || !strings.Contains(stderr, "is not a valid map") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	noSecrets(t, keys, stdout+stderr)
}

func TestUpRefusesAnUnsupportedHost(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("Linux runs the data plane (the lab tests `thinkpol up` there)")
	}
	nodes, refusal := []string{"server-1", "device-a"}, "no data plane on "+runtime.GOOS
	if runtime.GOOS == "darwin" {
		// A device runs on macOS (as root, on the real network: never
		// here); a server refuses before touching anything.
		nodes, refusal = []string{"server-1"}, "server mode needs Linux"
	}
	for _, node := range nodes {
		dir, keys := m0Node(t, node)
		args := append([]string{"up"}, at(dir, "-no-config")...)
		if node == "server-1" {
			// Without it, a device: one that would run here.
			args = append(args, "-mode", "server", "-server.roles", "relay", "-transports", "udp")
		}
		code, stdout, stderr := runCLI(t, args...)
		if code != 1 || !strings.Contains(stderr, refusal) {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q", node, code, stdout, stderr)
		}
		noSecrets(t, keys, stdout+stderr)
	}
}

// noSecrets fails if out holds any private key of the key directory.
func noSecrets(t *testing.T, keys, out string) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(keys, "*.key"))
	if len(files) == 0 {
		t.Fatal("no key files")
	}
	for _, file := range files {
		secrets := regexp.MustCompile(`sk:([0-9a-f]{64})"`).FindAllStringSubmatch(string(readTestFile(t, file)), -1)
		if len(secrets) == 0 {
			t.Fatalf("no private key in %s", file)
		}
		for _, secret := range secrets {
			if strings.Contains(out, secret[1]) {
				t.Fatalf("a private key of %s in the output", file)
			}
		}
	}
}

// up's help lists how the node is located and run and config.json's keys,
// each with its default.
func TestUpHelpListsTheFlags(t *testing.T) {
	code, _, stderr := runCLI(t, "up", "-h")
	for _, want := range []string{"  -config value", "  -data value", "  -cache value", "  -api-socket", "  -mode ", "  -transports.reality.redial.min-wait", "(default 2m)"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("exit %d, help misses %q:\n%s", code, want, stderr)
		}
	}
	if code != exitOK || strings.Contains(stderr, "THINKPOL_") {
		t.Errorf("exit %d, help:\n%s", code, stderr)
	}
}

// up reads no variable for a setting or a location.
func TestUpReadsNoVariables(t *testing.T) {
	node, _ := m0Node(t, "device-a")
	want, err := upConfig("up", env{}, at(node, "-no-config"))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"THINKPOL_MODE": "server", "THINKPOL_LOG_LEVEL": "debug", "THINKPOL_KILL_SWITCH": "true", "THINKPOL_FAIL_CLOSED_AFTER_CRASH": "false",
		"THINKPOL_STATE_DIR": "/none", "THINKPOL_MAP": "/none", "THINKPOL_API_SOCKET": "/none/api.sock", "THINKPOL_CONNECT": "false",
		"THINKPOL_CONNECT_ON_BOOT": "on", "THINKPOL_MAP_POLL": "1h",
	} {
		t.Setenv(k, v)
	}
	if got, err := upConfig("up", env{}, at(node, "-no-config")); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("with old variables set: %+v, %v, want %+v", got, err, want)
	}
}

// A configuration up can't run with exits EX_CONFIG (78), whatever it was
// wrong in; a flag it doesn't have is a usage error (64). The relative
// socket stops up short of running on this host should a check be lost.
func TestUpRefusesBadFlags(t *testing.T) {
	node, _ := m0Node(t, "device-a")
	for name, tc := range map[string]struct {
		args []string
		code int
		want string
	}{
		"a mode of earlier builds":                    {[]string{"-mode", "auto"}, exitConfig, `flag -mode: "auto": want tunnel, network, server`},
		"a server without roles":                      {[]string{"-mode", "server", "-transports", "udp"}, exitConfig, "a server with no role listed"},
		"a device disconnected without the local API": {[]string{"-connect=false", "-api-socket", ""}, exitConfig, "needs the local API"},
		"a relative API socket":                       {nil, exitConfig, `API socket "api.sock": want an absolute path`},
		"an old setting flag":                         {[]string{"-link-mtu", "1400"}, exitUsage, "-link-mtu"},
	} {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := runCLI(t, append(append([]string{"up"}, at(node, "-no-config", "-api-socket", "api.sock")...), tc.args...)...)
			if code != tc.code || !strings.Contains(stderr, tc.want) {
				t.Errorf("exit %d, stderr %q", code, stderr)
			}
		})
	}
}

// The service runs up with nothing but -service, so a node comes back with
// the settings of its config.json: what install writes as the command
// line, read by up, gives them.
func TestTheServiceRunsOnConfigJSON(t *testing.T) {
	node, _ := m0Node(t, "device-a")
	writeConfigFile(t, node, deviceSampleConfig)
	want, err := upConfig("up", env{}, at(node, "-service"))
	if err != nil {
		t.Fatal(err)
	}
	if !want.Defaults.KillSwitch || !want.FailClosedAfterCrash || !want.Service {
		t.Fatalf("the sample's settings: %+v", want)
	}
	def := service.Definition{Binary: service.BinaryPath, CrashTrace: agent.CrashTracePath()}
	for name, tc := range map[string]struct{ definition, args string }{
		"systemd": {string(service.SystemdUnit(def)), `ExecStart=(.+)`},
		"launchd": {string(service.LaunchdPlist(def)), `(?s)<key>ProgramArguments</key>\s*<array>(.+?)</array>`},
	} {
		m := regexp.MustCompile(tc.args).FindStringSubmatch(tc.definition)
		if m == nil || strings.Contains(tc.definition, "Environment") {
			t.Fatalf("%s:\n%s", name, tc.definition)
		}
		args := strings.Fields(regexp.MustCompile(`</?string>`).ReplaceAllString(m[1], " "))
		if len(args) < 2 || args[0] != service.BinaryPath || args[1] != "up" {
			t.Fatalf("%s runs %q", name, args)
		}
		if got, err := upConfig("up", env{}, append(args[2:], at(node)...)); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %q gives %+v, %v, want %+v", name, args, got, err, want)
		}
	}
}
