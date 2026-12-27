package agent

import (
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// The member's choices in preferences.pb stand over config.json's, which stand over the
// built-in ones (domain.Settle), and the status says so before the tunnel runs.
func TestAStartRunsWithTheMembersChoicesOverTheConfigs(t *testing.T) {
	s := newTestSpace(t)
	c := testConfig(withConfig(t, s.nodeDir(t, s.b, 1), `{"mode": "tunnel", "transports": {"udp": {}}, "defaults": {
		"connect_on_boot": true, "split_tunnel": "off", "routing_rules": ["cidr:192.0.2.0/24 -> direct"], "kill_switch": true}}`))
	choose(t, c, domain.Choices{KillSwitch: new(false), AllowLocalNetwork: new(true)})
	if err := ApplySettings(&c, configFlags(t)); err != nil {
		t.Fatal(err)
	}
	n, err := Prepare(c, Logs{}, testPlatform())
	if err != nil {
		t.Fatal(err)
	}
	want := domain.Settings{Mode: domain.ModeTunnel, ConnectOnBoot: true, AllowLocalNetwork: true,
		Rules: rules.Local{SplitTunnel: rules.SplitTunnelOff, Rules: parsedRules(t, "cidr:192.0.2.0/24 -> direct")}}
	got := n.Settings()
	got.Links, got.Sources = nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("runs with %+v, want %+v", got, want)
	}
	if st := n.Status(); !st.ConnectOnBoot || st.SplitTunnel != "off" || st.KillSwitch.On || !st.KillSwitch.AllowLocalNetwork {
		t.Errorf("status %+v", st)
	}
}

// A server has no cache, and none is made or looked at.
func TestAServerNeedsNoCache(t *testing.T) {
	s := newTestSpace(t)
	c := serverConfig(s.nodeDir(t, s.a, 1))
	writeFile(t, c.CacheDir, nil, 0o666)
	if _, err := Prepare(c, Logs{}, testPlatform()); err != nil {
		t.Error(err)
	}
	if err := os.Remove(c.CacheDir); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(c, Logs{}, testPlatform()); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(c.CacheDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a server made a cache: %v", err)
	}
}

func parsedRules(t *testing.T, texts ...string) []netmap.Rule {
	t.Helper()
	var out []netmap.Rule
	for _, text := range texts {
		r, err := netmap.ParseRule(text)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}
