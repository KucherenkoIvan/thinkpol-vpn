package agent

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

// Each choice is the member's, else config.json's device.defaults, else the
// built-in one, on its own; a member's "off" stands over the owner's "on".
func TestAChoiceFallsBackToTheOwnersThenTheBuiltIn(t *testing.T) {
	const builtIn = `{"mode": "tunnel", "transports": {"udp": {}}}`
	const owners = `{"mode": "tunnel", "transports": {"udp": {}}, "device": {"defaults": {
		"connect_on_boot": true, "split_tunnel": "off", "routing_rules": ["cidr:192.0.2.0/24 -> direct"], "kill_switch": true, "allow_local_network": true}}}`
	own := parsedRules(t, "cidr:192.0.2.0/24 -> direct")
	for name, tc := range map[string]struct {
		file   string
		chosen *preferencesv1.Preferences // nil: no file
		want   DeviceSettings
	}{
		"nothing set": {builtIn, nil, DeviceSettings{}},
		"the owner's": {owners, nil, DeviceSettings{ConnectOnBoot: true, Rules: rules.Local{SplitTunnel: rules.SplitTunnelOff, Rules: own}, KillSwitch: true, AllowLocalNetwork: true}},
		"the member's over the built-in": {builtIn, &preferencesv1.Preferences{
			ConnectOnBoot: proto.Bool(true), SplitTunnel: preferencesv1.SplitTunnel_SPLIT_TUNNEL_DOMESTIC_DIRECT.Enum(), KillSwitch: proto.Bool(true), AllowLocalNetwork: proto.Bool(true),
		}, DeviceSettings{ConnectOnBoot: true, Rules: rules.Local{SplitTunnel: rules.SplitTunnelDomesticDirect}, KillSwitch: true, AllowLocalNetwork: true}},
		"the member's over the owner's": {owners, &preferencesv1.Preferences{
			ConnectOnBoot: proto.Bool(false), SplitTunnel: preferencesv1.SplitTunnel_SPLIT_TUNNEL_SPACE.Enum(), KillSwitch: proto.Bool(false), AllowLocalNetwork: proto.Bool(false),
		}, DeviceSettings{Rules: rules.Local{Rules: own}}},
		"one of each": {owners, &preferencesv1.Preferences{KillSwitch: proto.Bool(false)},
			DeviceSettings{ConnectOnBoot: true, Rules: rules.Local{SplitTunnel: rules.SplitTunnelOff, Rules: own}, AllowLocalNetwork: true}},
		"no address rules, over the owner's": {owners, &preferencesv1.Preferences{AddressRules: &preferencesv1.AddressRules{}},
			DeviceSettings{ConnectOnBoot: true, Rules: rules.Local{SplitTunnel: rules.SplitTunnelOff}, KillSwitch: true, AllowLocalNetwork: true}},
		"the owner's mode": {`{"mode": "lan", "transports": {"udp": {}}}`, nil, DeviceSettings{RouteScope: routetable.RouteScopeLAN}},
		"the member's mode over the owner's": {`{"mode": "lan", "transports": {"udp": {}}}`, &preferencesv1.Preferences{RouteScope: preferencesv1.RouteScope_ROUTE_SCOPE_TUNNEL.Enum()},
			DeviceSettings{RouteScope: routetable.RouteScopeTunnel}},
		"a split tunnel of a newer binary": {builtIn, &preferencesv1.Preferences{SplitTunnel: preferencesv1.SplitTunnel(99).Enum()},
			DeviceSettings{Rules: rules.Local{SplitTunnel: rules.SplitTunnelOff}}},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.want.RouteScope == "" {
				tc.want.RouteScope = routetable.RouteScopeTunnel
			}
			s := newTestSpace(t)
			c := testConfig(withConfig(t, s.nodeDir(t, s.b, 1), tc.file))
			if tc.chosen != nil {
				writePreferences(t, c, tc.chosen)
			}
			if err := ApplySettings(&c, configFlags(t)); err != nil {
				t.Fatal(err)
			}
			n, err := Prepare(c, Logs{}, testPlatform())
			if err != nil {
				t.Fatal(err)
			}
			if got := n.settings(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("runs with %+v, want %+v", got, tc.want)
			}
			st := n.Status()
			if st.ConnectOnBoot != tc.want.ConnectOnBoot || st.SplitTunnel != tc.want.Rules.SplitTunnel.String() || st.KillSwitch.On != tc.want.KillSwitch || st.KillSwitch.AllowLocalNetwork != tc.want.AllowLocalNetwork {
				t.Errorf("status %+v, want %+v", st, tc.want)
			}
		})
	}
}

// What an older binary doesn't know stays in the file it rewrites, a field and a
// split tunnel both.
func TestARewriteKeepsWhatANewerBinaryWrote(t *testing.T) {
	s := newTestSpace(t)
	c := testConfig(s.nodeDir(t, s.b, 1))
	newer := &preferencesv1.Preferences{SplitTunnel: preferencesv1.SplitTunnel(99).Enum()}
	field := protowire.AppendString(protowire.AppendTag(nil, 1000, protowire.BytesType), "from later")
	newer.ProtoReflect().SetUnknown(field)
	writePreferences(t, c, newer)
	n, err := Prepare(c, Logs{}, testPlatform())
	if err != nil {
		t.Fatal(err)
	}
	if err := n.SetConnectOnBoot(true); err != nil {
		t.Fatal(err)
	}
	newer.ConnectOnBoot = proto.Bool(true)
	if got := storedPreferences(t, c); !proto.Equal(got, newer) {
		t.Errorf("stored %v, want %v", got, newer)
	}
}

// Choices that can't be read stop the start: read as none, they could turn the
// kill switch off.
func TestCorruptPreferencesStopTheStart(t *testing.T) {
	for name, data := range map[string][]byte{"cut short": {0x18}, "text": []byte("{\"kill_switch\": true}"), "empty": {}, "too large": make([]byte, preferencesLimit+1)} {
		s := newTestSpace(t)
		c := testConfig(s.nodeDir(t, s.b, 1))
		path := filepath.Join(c.DataDir, PreferencesFile)
		writeFile(t, path, data, 0o600)
		if _, err := Prepare(c, Logs{}, testPlatform()); !errors.As(err, new(*ConfigError)) || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: %v, want a ConfigError naming %s", name, err, path)
		}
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
