package agent

import (
	"errors"
	"flag"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// initFlags parses args as init's flags, on a host whose container check
// returns confined.
func initFlags(t *testing.T, confined error, args ...string) *ConfigInit {
	t.Helper()
	fs := flag.NewFlagSet("config init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ci := BindInitFlags(fs)
	ci.confined = func() error { return confined }
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return ci
}

// In each mode init writes a file up takes, 0600, that changes nothing: up
// reads the same settings from it as from the built-in defaults under the
// same flags. It holds every key of the mode that has a default.
func TestInitWritesTheDefaults(t *testing.T) {
	for name, tc := range map[string]struct{ init, up []string }{
		"tunnel":            {[]string{"-mode", "tunnel"}, []string{"-mode", "tunnel"}},
		"network":           {[]string{"-mode", "network"}, []string{"-mode", "network"}},
		"one transport":     {[]string{"-mode", "tunnel", "-transports", "udp"}, []string{"-transports", "udp"}},
		"server":            {[]string{"-mode", "server", "-roles", "relay", "-transports", "reality"}, []string{"-mode", "server", "-server.roles", "relay", "-transports", "reality"}},
		"server, all of it": {[]string{"-mode", "server", "-roles", "ingress,relay,egress", "-transports", "reality,udp", "-isolation", "supervisor"}, []string{"-mode", "server", "-server.roles", "ingress,relay,egress", "-transports", "reality,udp", "-server.isolation", "supervisor"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := configDir(t, nil)
			path, err := InitConfig(dir, initFlags(t, nil, tc.init...))
			if err != nil || path != filepath.Join(dir, ConfigFile) {
				t.Fatalf("%q, %v", path, err)
			}
			if fi, err := os.Lstat(path); err != nil || runtime.GOOS != "windows" && fi.Mode() != 0o600 {
				t.Fatalf("%v, %v", fi, err)
			}
			up := configFlags(t, tc.up...)
			got, want := Config{StateDir: dir}, Config{StateDir: configDir(t, nil), NoConfig: true}
			if err := errors.Join(ApplySettings(&got, configFlags(t)), ApplySettings(&want, up)); err != nil {
				t.Fatal(err)
			}
			want.StateDir, want.NoConfig = dir, false
			if !reflect.DeepEqual(got, want) {
				t.Errorf("up reads %+v, want %+v", got, want)
			}

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			// What up doesn't act on yet is written at its default too.
			file, inFile := defaultFileConfig(), map[string]bool{}
			if err := decodeConfigFile(data, &file, inFile); err != nil {
				t.Fatal(err)
			}
			if r, err := resolveConfig(builtinConfig(up), up); err != nil || !reflect.DeepEqual(file, r.FileConfig) {
				t.Errorf("the file reads %+v, want %+v, %v", file, r.FileConfig, err)
			}
			for _, k := range configKeys() {
				other := "server."
				if file.Mode == "server" {
					other = "device."
				}
				optional := k.field.Tag.Get("default") == "" || strings.HasPrefix(k.path, other) || k.entry != "" && !inFile[k.entry] || strings.HasPrefix(k.path, "transports.udp.redial.")
				if !optional && !inFile[k.path] {
					t.Errorf("no %s in\n%s", k.path, data)
				}
			}
			if strings.Contains(string(data), "2m0s") {
				t.Errorf("a duration not as its default is written:\n%s", data)
			}
		})
	}
}

// What init can't write a config.json from is refused as up refuses it,
// with nothing written; a server has to be given its roles and transports,
// and outside a container its isolation.
func TestInitRefuses(t *testing.T) {
	bareHost := errors.New("a host")
	for name, tc := range map[string]struct {
		confined error
		args     []string
		want     string
	}{
		"no mode":                     {nil, []string{"-transports", "udp"}, "-mode is required"},
		"an unknown mode":             {nil, []string{"-mode", "device"}, "want tunnel, network, server"},
		"a server without roles":      {nil, []string{"-mode", "server", "-transports", "udp"}, "a server needs -roles"},
		"a server without transports": {nil, []string{"-mode", "server", "-roles", "relay"}, "-transports"},
		"a server with an empty role": {nil, []string{"-mode", "server", "-roles", "", "-transports", "udp"}, "no role listed"},
		"an unknown role":             {nil, []string{"-mode", "server", "-roles", "exit", "-transports", "udp"}, `"exit"`},
		"a device with roles":         {nil, []string{"-mode", "tunnel", "-roles", "relay"}, "a server's section"},
		"a device with an isolation":  {nil, []string{"-mode", "network", "-isolation", "supervisor"}, "a server's section"},
		"a server on a bare host":     {bareHost, []string{"-mode", "server", "-roles", "relay", "-transports", "udp"}, "needs -isolation supervisor: a host"},
		"container said, a bare host": {bareHost, []string{"-mode", "server", "-roles", "relay", "-transports", "udp", "-isolation", "container"}, "needs -isolation supervisor: a host"},
	} {
		dir := configDir(t, nil)
		_, err := InitConfig(dir, initFlags(t, tc.confined, tc.args...))
		if !errors.As(err, new(*ConfigError)) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want a ConfigError with %q", name, err, tc.want)
		}
		if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
			t.Errorf("%s: left %v, %v", name, left, err)
		}
	}
	if _, err := InitConfig(configDir(t, nil), initFlags(t, bareHost, "-mode", "server", "-roles", "relay", "-transports", "udp", "-isolation", "supervisor")); err != nil {
		t.Errorf("supervisor on a bare host: %v", err)
	}
}

// Anything named config.json stays as it is, a symlink and what it points
// at too, and nothing is left beside it.
func TestInitNeverReplacesAConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no symlinks without a privilege")
	}
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	for name, put := range map[string]func(path string) error{
		"a file":             func(p string) error { return os.WriteFile(p, []byte("mine"), 0o644) },
		"a dangling symlink": func(p string) error { return os.Symlink(elsewhere, p) },
		"a directory":        func(p string) error { return os.Mkdir(p, 0o700) },
	} {
		dir := configDir(t, nil)
		path := filepath.Join(dir, ConfigFile)
		if err := put(path); err != nil {
			t.Fatal(err)
		}
		before, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = InitConfig(dir, initFlags(t, nil, "-mode", "tunnel"))
		if !errors.Is(err, fs.ErrExist) || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: %v", name, err)
		}
		after, err := os.Lstat(path)
		if err != nil || !os.SameFile(before, after) || after.Mode() != before.Mode() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
			t.Errorf("%s: now %v, %v", name, after, err)
		}
		if left, err := os.ReadDir(dir); err != nil || len(left) != 1 {
			t.Errorf("%s: left %v, %v", name, left, err)
		}
	}
	if _, err := os.Lstat(elsewhere); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("written through the symlink: %v", err)
	}
}
