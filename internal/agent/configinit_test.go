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

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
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
// same flags. It holds every key that has a default, but those the space may set for the
// node, and for a node that runs closed off a member's.
func TestInitWritesTheDefaults(t *testing.T) {
	for name, tc := range map[string]struct{ init, up []string }{
		"tunnel":                      {[]string{"-mode", "tunnel"}, []string{"-mode", "tunnel"}},
		"lan":                         {[]string{"-mode", "lan"}, []string{"-mode", "lan"}},
		"one transport":               {[]string{"-mode", "tunnel", "-transports", "udp"}, []string{"-transports", "udp"}},
		"tunnel and ingress":          {[]string{"-mode", "tunnel", "-allow", "ingress"}, []string{"-mode", "tunnel", "-allow", "ingress"}},
		"closed off, nothing allowed": {[]string{"-isolation", "container", "-transports", "reality"}, []string{"-isolation", "container", "-transports", "reality"}},
		"closed off, all of it":       {[]string{"-isolation", "supervisor", "-allow", "ingress,relay,egress", "-transports", "reality,udp"}, []string{"-isolation", "supervisor", "-allow", "ingress,relay,egress", "-transports", "reality,udp"}},
	} {
		t.Run(name, func(t *testing.T) {
			path := located(configDir(t, nil)).ConfigPath
			if err := InitConfig(path, initFlags(t, nil, tc.init...)); err != nil {
				t.Fatal(err)
			}
			if fi, err := os.Lstat(path); err != nil || runtime.GOOS != "windows" && fi.Mode() != 0o600 {
				t.Fatalf("%v, %v", fi, err)
			}
			up := configFlags(t, tc.up...)
			got, want := Config{ConfigPath: path}, Config{ConfigPath: located(configDir(t, nil)).ConfigPath, NoConfig: true}
			if err := errors.Join(ApplySettings(&got, configFlags(t)), ApplySettings(&want, up)); err != nil {
				t.Fatal(err)
			}
			want.ConfigPath, want.NoConfig = path, false
			settled := [2]domain.Settings{}
			for i, c := range []*Config{&got, &want} {
				s := domain.Settle(domain.Choices{}, c.Defaults, domain.Choices{})
				s.Sources = nil
				settled[i], c.Defaults = s, domain.Choices{}
			}
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(settled[0], settled[1]) {
				t.Errorf("up reads %+v, want %+v", got, want)
			}

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			file, inFile := defaultFileConfig(), map[string]bool{}
			if err := decodeConfigFile(data, &file, inFile); err != nil {
				t.Fatal(err)
			}
			if r, err := resolveConfig(builtinConfig(up), up); err != nil || !reflect.DeepEqual(file, r.FileConfig) {
				t.Errorf("the file reads %+v, want %+v, %v", file, r.FileConfig, err)
			}
			for _, k := range configKeys() {
				spaces := strings.HasPrefix(k.path, "defaults.") || k.path == "link_redial_interval_ms" || k.path == "suspend_idle_links" ||
					strings.HasSuffix(k.path, ".wakeup_limit_seconds") || strings.Contains(k.path, ".idle_check.")
				if spaces && inFile[k.path] {
					t.Errorf("%s, which nobody asked for, in\n%s", k.path, data)
				}
				optional := spaces || k.field.Tag.Get("default") == "" || k.path == "fail_closed_after_crash" && file.Isolation != "" || k.entry != "" && !inFile[k.entry]
				if !optional && !inFile[k.path] {
					t.Errorf("no %s in\n%s", k.path, data)
				}
			}
		})
	}
}

// A setting that isn't its default is written as it is, a false one too.
func TestEncodeConfigFileWritesTheSettings(t *testing.T) {
	const file = `{"mode": "tunnel", "dns": {"enabled": false}, "fail_closed_after_crash": false,
		"transports": {"reality": {"redial": {"min_wait": "90s", "max_attempts_h": 7}}, "udp": {}}}`
	want, err := resolveConfig([]byte(file), nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := encodeConfigFile(want.FileConfig)
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolveConfig(data, nil)
	if err != nil || !reflect.DeepEqual(got.FileConfig, want.FileConfig) {
		t.Errorf("%v: wrote\n%s\nfor\n%s", err, data, file)
	}
}

// Of inits run at once one writes its file, whole, the rest find it there,
// and nothing else is left.
func TestInitsAtOnceWriteOneWholeFile(t *testing.T) {
	path := located(configDir(t, nil)).ConfigPath
	want, _, err := initFlags(t, nil, "-mode", "tunnel").file()
	if err != nil {
		t.Fatal(err)
	}
	const n = 16
	errs := make(chan error, n)
	for range n {
		go func() { errs <- createConfigFile(path, want) }()
	}
	wrote := 0
	for range n {
		if err := <-errs; err == nil {
			wrote++
		} else if !errors.Is(err, fs.ErrExist) {
			t.Error(err)
		}
	}
	got, err := os.ReadFile(path)
	entries, derr := os.ReadDir(filepath.Dir(path))
	if wrote != 1 || err != nil || string(got) != string(want) || derr != nil || len(entries) != 1 {
		t.Errorf("%d wrote; %v, %v, left %v\n%s", wrote, err, derr, entries, got)
	}
}

// What init can't write a config.json from is refused as up refuses it,
// with nothing written; a node that runs closed off has to be given its
// transports, and outside a container isolation supervisor.
func TestInitRefuses(t *testing.T) {
	bareHost := errors.New("a host")
	for name, tc := range map[string]struct {
		confined error
		args     []string
		want     string
	}{
		"no mode":                     {nil, []string{"-transports", "udp"}, "-mode tunnel or lan is required"},
		"an unknown mode":             {nil, []string{"-mode", "device"}, "want tunnel, lan"},
		"closed off, no transports":   {nil, []string{"-isolation", "container", "-allow", "relay"}, "-transports"},
		"an unknown switch":           {nil, []string{"-mode", "lan", "-allow", "exit"}, `flag -allow: "exit"`},
		"an unknown isolation":        {nil, []string{"-isolation", "jail", "-transports", "udp"}, `flag -isolation: "jail"`},
		"a mode and an isolation":     {nil, []string{"-mode", "lan", "-isolation", "supervisor", "-transports", "udp"}, `not with "isolation"`},
		"container said, a bare host": {bareHost, []string{"-isolation", "container", "-transports", "udp"}, "needs -isolation supervisor: a host"},
	} {
		dir := configDir(t, nil)
		err := InitConfig(located(dir).ConfigPath, initFlags(t, tc.confined, tc.args...))
		if !errors.As(err, new(*ConfigError)) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want a ConfigError with %q", name, err, tc.want)
		}
		if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
			t.Errorf("%s: left %v, %v", name, left, err)
		}
	}
	if err := InitConfig(located(configDir(t, nil)).ConfigPath, initFlags(t, bareHost, "-isolation", "supervisor", "-transports", "udp")); err != nil {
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
		path := located(configDir(t, []byte("theirs"))).ConfigPath
		dir := filepath.Dir(path)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := put(path); err != nil {
			t.Fatal(err)
		}
		before, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		err = InitConfig(path, initFlags(t, nil, "-mode", "tunnel"))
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
