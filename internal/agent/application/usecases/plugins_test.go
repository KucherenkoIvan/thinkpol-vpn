package usecases_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// pluginMachine is a machine with plugins, in memory. It fails the test where the config
// names a program that isn't there, or anything is changed while it isn't held.
type pluginMachine struct {
	*testing.T
	held           bool
	tried          string            // the copy of a file, by its content
	programs       map[string]string // contents by path
	paths, options map[string]string // the config's, by transport
	fails          map[string]error
}

func newPluginMachine(t *testing.T) (*pluginMachine, *usecases.PluginCommands) {
	m := &pluginMachine{T: t, programs: map[string]string{}, paths: map[string]string{}, options: map[string]string{}, fails: map[string]error{}}
	return m, &usecases.PluginCommands{Programs: m, Config: pluginConfig{m}, BuiltIn: []string{"udp"}}
}

func (m *pluginMachine) check() {
	m.Helper()
	if !m.held {
		m.Error("changed while somebody else may change it")
	}
	for name, path := range m.paths {
		if _, ok := m.programs[path]; !ok {
			m.Errorf("the config names %s for %s, which isn't there", path, name)
		}
	}
}

func (m *pluginMachine) Hold() (func(), error) {
	m.held = m.fails["hold"] == nil
	return func() { m.held, m.tried = false, "" }, m.fails["hold"]
}

func (m *pluginMachine) Try(_ context.Context, file string) (domain.Plugin, error) {
	m.check()
	m.tried = file
	return domain.Plugin{Name: "pigeon", Version: "7"}, m.fails["try"]
}

func (m *pluginMachine) Path(name string) string { return "plugins/" + name }

func (m *pluginMachine) Install(name string) error {
	if err := m.fails["install"]; err != nil {
		return err
	}
	m.programs[m.Path(name)] = m.tried
	m.check()
	return nil
}

func (m *pluginMachine) Remove(path string) error {
	delete(m.programs, path)
	m.check()
	return nil
}

type pluginConfig struct{ *pluginMachine }

func (c pluginConfig) Programs() (map[string]string, error) { return c.paths, nil }

func (c pluginConfig) CheckOptions(options []byte) error {
	if string(options) == "bad" {
		return errors.New("no JSON")
	}
	return nil
}

func (c pluginConfig) Naming(name, path string, options []byte) (func() error, error) {
	return c.edited(func() {
		c.paths[name] = path
		if options != nil {
			c.options[name] = string(options)
		}
	})
}

func (c pluginConfig) Without(name string) (func() error, error) {
	return c.edited(func() { delete(c.paths, name) })
}

func (c pluginConfig) edited(edit func()) (func() error, error) {
	return func() error {
		if err := c.fails["save"]; err != nil {
			return err
		}
		edit()
		c.check()
		return nil
	}, c.fails["edit"]
}

func (m *pluginMachine) has(programs, paths map[string]string) {
	m.Helper()
	if m.held || m.tried != "" || !maps.Equal(m.programs, programs) || !maps.Equal(m.paths, paths) {
		m.Errorf("held %v, left %q, programs %v, the config %v; want %v and %v", m.held, m.tried, m.programs, m.paths, programs, paths)
	}
}

func yes() error { return nil }

func TestAPluginIsInstalledReplacedAndRemoved(t *testing.T) {
	m, c := newPluginMachine(t)
	as, about, err := c.Add(t.Context(), "v7", "", []byte("{}"))
	if err != nil || as != "pigeon" || about != (domain.Plugin{Name: "pigeon", Version: "7"}) {
		t.Fatalf("added %s, %+v, %v", as, about, err)
	}
	if _, _, err := c.Add(t.Context(), "v8", "", nil); err != nil {
		t.Fatal(err)
	}
	if m.options["pigeon"] != "{}" {
		t.Errorf("its options are %q", m.options["pigeon"])
	}
	m.has(map[string]string{"plugins/pigeon": "v8"}, map[string]string{"pigeon": "plugins/pigeon"})

	stay := errors.New("no")
	if err := c.Remove("pigeon", func() error { return stay }); !errors.Is(err, stay) {
		t.Errorf("removed against the answer: %v", err)
	}
	if err := c.Remove("raven", yes); !errors.Is(err, domain.ErrNoPlugin) {
		t.Errorf("removed one that isn't there: %v", err)
	}
	m.has(map[string]string{"plugins/pigeon": "v8"}, map[string]string{"pigeon": "plugins/pigeon"})
	if err := c.Remove("pigeon", yes); err != nil {
		t.Error(err)
	}
	m.has(map[string]string{}, map[string]string{})
}

// Whatever stops an installation, the plugin before still runs at the next start.
func TestAPluginThatIsRefusedChangesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		fails, as, options string
		replaced           bool // the program is, and the config still names it
	}{
		"somebody else installs":  {fails: "hold"},
		"bad options":             {options: "bad"},
		"no plugin":               {fails: "try"},
		"a built-in name":         {as: "udp"},
		"a config a node refuses": {fails: "edit"},
		"no room":                 {fails: "install"},
		"the config isn't saved":  {fails: "save", replaced: true},
	} {
		t.Run(name, func(t *testing.T) {
			m, c := newPluginMachine(t)
			if _, _, err := c.Add(t.Context(), "v7", "", nil); err != nil {
				t.Fatal(err)
			}
			var options []byte
			if tc.options != "" {
				options = []byte(tc.options)
			}
			broken := errors.New("broken")
			m.fails[tc.fails] = broken
			_, _, err := c.Add(t.Context(), "v8", tc.as, options)
			if err == nil || tc.fails != "" && !errors.Is(err, broken) {
				t.Errorf("added: %v", err)
			}
			program := "v7"
			if tc.replaced {
				program = "v8"
			}
			m.has(map[string]string{"plugins/pigeon": program}, map[string]string{"pigeon": "plugins/pigeon"})
			if slices.Contains([]string{"hold", "edit", "save"}, tc.fails) {
				if err := c.Remove("pigeon", yes); !errors.Is(err, broken) {
					t.Errorf("removed: %v", err)
				}
				m.has(map[string]string{"plugins/pigeon": program}, map[string]string{"pigeon": "plugins/pigeon"})
			}
		})
	}
}
