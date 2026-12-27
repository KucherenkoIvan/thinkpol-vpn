package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
)

var _ ports.PluginConfig = pluginConfig{}

func needsPrograms(t *testing.T) {
	t.Helper()
	if err := program.Supported(); err != nil {
		t.Skip(err)
	}
}

// configured is a machine's ConfigFile, and what tells whether it is want.
func configured(t *testing.T, config string) (c pluginConfig, is func(want string)) {
	c = pluginConfig{located(configDir(t, []byte(config))).ConfigPath}
	compact := func(b []byte) string {
		t.Helper()
		var out bytes.Buffer
		if err := json.Compact(&out, b); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	return c, func(want string) {
		t.Helper()
		got, err := os.ReadFile(c.path)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := compact(got), compact([]byte(want)); got != want {
			t.Errorf("config %s\nwant %s", got, want)
		}
	}
}

func TestAPluginIsNamedInTheConfigThatIsThere(t *testing.T) {
	needsPrograms(t)
	const before, after = `{"transports": {`, `"udp": {"redial": "off"}}, "mode": "tunnel", "log_level": "debug"}`
	c, is := configured(t, before+after)
	saved := func(save func() error, err error) {
		t.Helper()
		if err == nil {
			err = save()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	options := []byte(`{"key": "<secret>"}`)
	if err := c.CheckOptions(options); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Naming("pigeon", "/opt/pigeon", options); err != nil {
		t.Fatal(err)
	}
	is(before + after) // not saved yet
	saved(c.Naming("pigeon", "/opt/pigeon", options))
	is(before + `"pigeon": {"options": {"key": "<secret>"}, "program": "/opt/pigeon"}, ` + after)
	saved(c.Naming("pigeon", "/opt/newer", nil))
	is(before + `"pigeon": {"options": {"key": "<secret>"}, "program": "/opt/newer"}, ` + after)
	if got, err := c.Programs(); err != nil || len(got) != 1 || got["pigeon"] != "/opt/newer" {
		t.Errorf("programs %v, %v", got, err)
	}
	saved(c.Without("pigeon"))
	is(before + after)
}

func TestAConfigThatNoNodeWouldTakeIsNotSaved(t *testing.T) {
	needsPrograms(t)
	for name, config := range map[string]string{
		"supervisor mode": `{"isolation": "supervisor", "relay": {}, "transports": {"udp": {}}}`,
		"transports null": `{"mode": "tunnel", "transports": null}`,
		"refused before":  `{"mode": "tunnel", "transports": {"udp": {}}, "colour": "red"}`,
	} {
		c, _ := configured(t, config)
		if _, err := c.Naming("pigeon", "/opt/pigeon", nil); !errors.As(err, new(*ConfigError)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	c, _ := configured(t, `{"mode": "tunnel", "transports": {"pigeon": {"program": "/opt/pigeon"}}}`)
	if _, err := c.Without("pigeon"); err == nil {
		t.Error("the only transport goes")
	}
	none := pluginConfig{c.path + ".none"}
	if _, err := none.Naming("pigeon", "/opt/pigeon", nil); !errors.As(err, new(*ConfigError)) {
		t.Errorf("no config.json: %v", err)
	}
	if got, err := none.Programs(); err != nil || len(got) != 0 {
		t.Errorf("no config.json: programs %v, %v", got, err)
	}
	for _, options := range []string{`{"key": `, `[1]`} {
		if err := c.CheckOptions([]byte(options)); err == nil {
			t.Errorf("options %s are taken", options)
		}
	}
}
