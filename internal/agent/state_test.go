package agent

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/servers"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func TestLoadStateOpensTheNodesSection(t *testing.T) {
	s := newTestSpace(t)
	dir := s.nodeDir(t, s.b, 7)
	st, err := LoadState(located(dir))
	if err != nil {
		t.Fatal(err)
	}
	if st.Keys != s.b || st.Section.Node.ID != s.b.ID || st.Map.Header().Version != 7 || st.Trust.SpaceID != s.id {
		t.Fatalf("state: keys %v, section of %v, version %d, space %v", st.Keys, st.Section.Node.ID, st.Map.Header().Version, st.Trust.SpaceID)
	}
	if len(st.Unexpected) != 0 {
		t.Fatalf("unexpected entries %v", st.Unexpected)
	}
}

// The node's public file names the space's first signing key for good.
func TestANodeStartsOnAMapOfARecoveredSpace(t *testing.T) {
	s := newTestSpace(t)
	c := located(s.nodeDir(t, s.b, 7))
	writeFile(t, c.MapPath(), s.recovered(t, 3).build(t, 2), 0o600)
	st, err := LoadState(c)
	if err != nil {
		t.Fatal(err)
	}
	if h := st.Map.Header(); h.KeyEpoch != 3 || h.Version != 2 {
		t.Fatalf("started on epoch %d, version %d", h.KeyEpoch, h.Version)
	}
	if _, err := st.Map.Next(s.build(t, 9)); err == nil {
		t.Error("the old key's map was taken")
	}
}

// Windows has one directory for the places.
func TestPlacesInTheDataDirectoryAreExpected(t *testing.T) {
	s := newTestSpace(t)
	c := located(s.nodeDir(t, s.b, 1))
	c.ConfigPath, c.CacheDir = filepath.Join(c.DataDir, ConfigFile), filepath.Join(c.DataDir, "cache")
	writeFile(t, c.ConfigPath, []byte("{}"), 0o600)
	if err := os.Mkdir(c.CacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if st, err := LoadState(c); err != nil || len(st.Unexpected) != 0 {
		t.Fatalf("unexpected %v, %v", st.Unexpected, err)
	}
}

func TestLoadStateReportsUnexpectedEntries(t *testing.T) {
	s := newTestSpace(t)
	dir := s.nodeDir(t, s.b, 1)
	c := located(dir)
	choose(t, c, domain.Choices{KillSwitch: new(true)})
	writeFile(t, filepath.Join(c.DataDir, CrashTraceFile), []byte("panic: boom\n"), 0o600)
	// What an earlier layout left is no one's: nothing reads it.
	stranger, old := filepath.Join(c.DataDir, SpaceDir, "notes.txt"), filepath.Join(c.DataDir, "rules.local")
	writeFile(t, stranger, []byte("x"), 0o600)
	writeFile(t, old, []byte("preset off\n"), 0o600)
	st, err := LoadState(c)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(slices.Values(st.Unexpected)); !slices.Equal(got, []string{old, stranger}) {
		t.Fatalf("unexpected %v", st.Unexpected)
	}
}

func TestLoadStateRefuses(t *testing.T) {
	other := newTestSpace(t)
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, s *testSpace, dir string)
		want   string
	}{
		{"no key file", func(t *testing.T, _ *testSpace, dir string) { remove(t, dir, NodeKeyFile) }, "node.key"},
		{"no trust", func(t *testing.T, _ *testSpace, dir string) { remove(t, dir, TrustFile) }, "space.pub"},
		{"no map", func(t *testing.T, _ *testSpace, dir string) { remove(t, dir, MapFileName) }, "map.bin"},
		{"the space's signing key", func(t *testing.T, _ *testSpace, dir string) {
			writeFile(t, filepath.Join(dir, "space.key"), []byte("x"), 0o600)
		}, "no place on a node"},
		{"the space's recovery key", func(t *testing.T, _ *testSpace, dir string) {
			writeFile(t, filepath.Join(dir, "recovery.key"), []byte("x"), 0o600)
		}, "no place on a node"},
		{"the maps' link secrets", func(t *testing.T, _ *testSpace, dir string) {
			writeFile(t, filepath.Join(dir, "link-secrets.json"), []byte("x"), 0o600)
		}, "no place on a node"},
		{"a map signed by another key", func(t *testing.T, _ *testSpace, dir string) {
			copyFile(t, filepath.Join(located(other.nodeDir(t, other.b, 1)).DataDir, SpaceDir, TrustFile), filepath.Join(dir, TrustFile))
		}, "not a valid map"},
		{"a tampered map", func(t *testing.T, s *testSpace, dir string) {
			env := s.build(t, 1)
			env[len(env)-1] ^= 1
			writeFile(t, filepath.Join(dir, MapFileName), env, 0o600)
		}, "not a valid map"},
		{"another node's id", func(t *testing.T, s *testSpace, dir string) {
			k := s.b
			k.ID = s.a.ID
			copyFile(t, filepath.Join(located(s.nodeDir(t, k, 1)).DataDir, SpaceDir, NodeKeyFile), filepath.Join(dir, NodeKeyFile))
		}, "the key file says"},
		{"a map too large", func(t *testing.T, _ *testSpace, dir string) {
			writeFile(t, filepath.Join(dir, MapFileName), make([]byte, netmap.MaxEnvelopeSize+1), 0o600)
		}, "larger than 16777216 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestSpace(t)
			dir := s.nodeDir(t, s.b, 1)
			tc.mutate(t, s, filepath.Join(located(dir).DataDir, SpaceDir))
			_, err := LoadState(located(dir))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error with %q", err, tc.want)
			}
		})
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, to, b, 0o600)
}

func remove(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

func TestNodeKeysNeverPrint(t *testing.T) {
	k := NodeKeys{ID: netmap.NodeID{1}, Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	c := servers.WorkerConfig{Keys: k, Map: []byte("map")}
	for _, s := range []string{fmt.Sprint(k), fmt.Sprintf("%v %+v %#v", k, k, k), fmt.Sprint(c), fmt.Sprintf("%+v", c)} {
		for _, secret := range [][]byte{k.Map[:], k.WireGuard[:]} {
			if strings.Contains(s, hex.EncodeToString(secret)) || bytes.Contains([]byte(s), secret) {
				t.Fatalf("a private key in %q", s)
			}
		}
	}
}

func TestWorkerConfigRoundTrip(t *testing.T) {
	s := newTestSpace(t)
	redial := map[string]path.LossRedial{"reality": {Off: true, MinWait: 5 * time.Minute, MaxPerHour: 2}}
	defaults := domain.Choices{RedialInterval: new(time.Minute), Links: map[string]netmap.LinkTiming{
		"reality": {WakeupLimit: new(8 * time.Second), IdleCheck: &netmap.IdleCheck{Min: time.Minute, Max: 2 * time.Minute}}}}
	c := servers.WorkerConfig{Keys: s.a, Trust: s.trust(), Map: s.build(t, 3), Interface: "tp0",
		LossRedial: redial, Defaults: defaults,
		TransportOptions: map[string]json.RawMessage{"reality": json.RawMessage(`{"connect_timeout":"3s"}`), "udp": json.RawMessage(`{}`)}, DNS: true, DNSUpstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53"), netip.MustParseAddrPort("[2001:db8::53]:5353")}, EgressInterface: true}
	b, err := c.Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := servers.DecodeWorkerConfig(b)
	if err != nil {
		t.Fatal(err)
	}
	if !got.SameNode(c) || !bytes.Equal(got.Map, c.Map) || got.Interface != "tp0" ||
		!reflect.DeepEqual(got.LossRedial, redial) || !reflect.DeepEqual(got.Defaults, defaults) || !got.DNS || !got.EgressInterface || !slices.Equal(got.DNSUpstreams, c.DNSUpstreams) ||
		!reflect.DeepEqual(got.TransportOptions, c.TransportOptions) {
		t.Fatalf("round trip: %v", got)
	}
	other := c
	other.Keys = s.b
	if other.SameNode(c) {
		t.Fatal("another node's keys count as the same node")
	}
	for _, bad := range []string{`{"version":1}`, `{"version":2,"node-id":"00"}`, `not json`} {
		if _, err := servers.DecodeWorkerConfig([]byte(bad)); err == nil {
			t.Fatalf("decoded %s", bad)
		}
	}
	if _, err := servers.DecodeWorkerConfig(bytes.Replace(b, []byte(hex.EncodeToString(s.a.Map[:])), []byte("zz"), 1)); err == nil ||
		!strings.Contains(err.Error(), "map-key") {
		t.Fatalf("a bad map key: %v", err)
	}
}

// A map of an older format, from before the switches, stops a start, which says how to
// move the node across; a running node refuses it without that advice: it keeps its map
// and needs only one from a current builder.
func TestAMapOfAnOlderFormatIsRefused(t *testing.T) {
	const refused, advice = "netmap: unsupported map format: format 1, this node reads 2", "stop the node, replace the binary and the map together"
	s := newTestSpace(t)
	env := s.buildFormatOne(t, 2)

	dir := s.nodeDir(t, s.b, 1)
	writeFile(t, located(dir).MapPath(), env, 0o600)
	_, err := LoadState(located(dir))
	if !errors.Is(err, netmap.ErrUnsupportedFormat) || !strings.Contains(err.Error(), refused) || !strings.Contains(err.Error(), advice) {
		t.Errorf("at a start: %v", err)
	}

	var logs bytes.Buffer
	m, r := membershipOf(t, s.verified(t, 1), s.b, false, everything), &report{}
	maps := usecases.MapCommands{Member: m, Conn: domain.NewConnection(false, false), Report: r, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	if _, taken := maps.Take(env); taken || m.Map().Header().Version != 1 || r.mapsRefused != 1 {
		t.Errorf("a running node took the map: it holds version %d, %d refused", m.Map().Header().Version, r.mapsRefused)
	}
	if !strings.Contains(logs.String(), refused) || strings.Contains(logs.String(), advice) {
		t.Errorf("while running:\n%s", &logs)
	}
}
