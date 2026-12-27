package agent

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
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
	writePreferences(t, c, &preferencesv1.Preferences{KillSwitch: proto.Bool(true)})
	writeFile(t, filepath.Join(c.DataDir, CrashTraceFile), []byte("panic: boom\n"), 0o600)
	// What an earlier layout left is no one's: nothing reads it.
	stranger, old := filepath.Join(c.spaceDir(), "notes.txt"), filepath.Join(c.DataDir, "rules.local")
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
			writeFile(t, filepath.Join(dir, TrustFile), trustText(netmap.Trust{
				SpaceID: other.id, SigningKey: other.signing.Public().(ed25519.PublicKey), RecoveryKey: other.recovery,
			}), 0o600)
		}, "not a valid map"},
		{"a tampered map", func(t *testing.T, s *testSpace, dir string) {
			env := s.build(t, 1)
			env[len(env)-1] ^= 1
			writeFile(t, filepath.Join(dir, MapFileName), env, 0o600)
		}, "not a valid map"},
		{"another node's id", func(t *testing.T, s *testSpace, dir string) {
			k := s.b
			k.ID = s.a.ID
			writeFile(t, filepath.Join(dir, NodeKeyFile), nodeKeyText(k), 0o600)
		}, "the key file says"},
		{"a map too large", func(t *testing.T, _ *testSpace, dir string) {
			writeFile(t, filepath.Join(dir, MapFileName), make([]byte, netmap.MaxEnvelopeSize+1), 0o600)
		}, "larger than 16777216 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestSpace(t)
			dir := s.nodeDir(t, s.b, 1)
			tc.mutate(t, s, located(dir).spaceDir())
			_, err := LoadState(located(dir))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error with %q", err, tc.want)
			}
		})
	}
}

func remove(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

func TestKeyFilesParse(t *testing.T) {
	k := NodeKeys{ID: netmap.NodeID{1, 2, 3}, Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	got, err := parseNodeKeys("node.key", nodeKeyText(k))
	if err != nil || got != k {
		t.Fatalf("got %v, %v", got, err)
	}
	// Unquoted values read the same.
	plain := strings.ReplaceAll(string(nodeKeyText(k)), `"`, "")
	if got, err := parseNodeKeys("node.key", []byte(plain)); err != nil || got != k {
		t.Fatalf("unquoted: %v, %v", got, err)
	}
	mapHex := hex.EncodeToString(k.Map[:])
	for _, tc := range []struct{ name, file, want string }{
		{"unknown field", string(nodeKeyText(k)) + "extra: \"" + mapHex + "\"\n", `node.key:5: unknown field "extra"`},
		{"twice", string(nodeKeyText(k)) + "node-id: \"tpnid:01\"\n", "node.key:5: node-id given twice"},
		{"missing", strings.Replace(string(nodeKeyText(k)), "map-private-key", "# map-private-key", 1), "map-private-key is missing"},
		{"not a field", string(nodeKeyText(k)) + "junk\n", "node.key:5: not a `field: value` line"},
		{"bad key", strings.Replace(string(nodeKeyText(k)), mapHex, mapHex[2:], 1), "map-private-key: must be 32 hex bytes"},
		{"zero id", strings.Replace(string(nodeKeyText(k)), k.ID.String(), netmap.NodeID{}.String(), 1), "node-id is zero"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseNodeKeys("node.key", []byte(tc.file))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), mapHex) {
				t.Fatalf("the error quotes the private key: %v", err)
			}
		})
	}
}

// The node's own reader takes node.key and space.pub only with their
// fields' typed values: a value of any other kind, or an untyped one, is
// refused naming the field, and never quoted.
func TestKeyFilesRefuseAValueOfAnotherKind(t *testing.T) {
	k := NodeKeys{ID: netmap.NodeID{1, 2, 3}, Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	tr := newTestSpace(t).trust()
	prefixes := []string{""} // untyped
	for _, f := range keyfile.Fields() {
		if f.Prefix != "" {
			prefixes = append(prefixes, f.Prefix)
		}
	}
	for _, file := range []struct {
		layout keyfile.File
		text   string
		parse  func([]byte) error
	}{
		{keyfile.NodeKey(), string(nodeKeyText(k)), func(b []byte) error { _, err := parseNodeKeys("node.key", b); return err }},
		{keyfile.SpacePublic(), string(trustText(tr)), func(b []byte) error { _, err := parseTrust("space.pub", b); return err }},
	} {
		if err := file.parse([]byte(file.text)); err != nil {
			t.Fatalf("%s as written: %v", file.layout.Name, err)
		}
		for _, field := range file.layout.Fields() {
			typed := field.Name + `: "` + field.Prefix
			if !strings.Contains(file.text, typed) {
				t.Fatalf("%s has no %s", file.layout.Name, typed)
			}
			for _, other := range prefixes {
				if other == field.Prefix {
					continue
				}
				t.Run(file.layout.Name+"/"+field.Name+"/"+other, func(t *testing.T) {
					err := file.parse([]byte(strings.Replace(file.text, typed, field.Name+`: "`+other, 1)))
					if err == nil || !strings.Contains(err.Error(), field.Name+": ") {
						t.Fatalf("got %v, want a refusal naming %s", err, field.Name)
					}
					for _, secret := range []string{hex.EncodeToString(k.Map[:]), hex.EncodeToString(k.WireGuard[:])} {
						if strings.Contains(err.Error(), secret) {
							t.Fatalf("the error quotes a private key: %v", err)
						}
					}
				})
			}
		}
	}
}

func TestNodeKeysNeverPrint(t *testing.T) {
	k := NodeKeys{ID: netmap.NodeID{1}, Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	c := WorkerConfig{Keys: k, Map: []byte("map")}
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
	links := map[string]path.LinkOptions{"reality": {
		Timing:     transport.Timing{WakeupLimit: 8 * time.Second, IdleCheckMin: time.Minute, IdleCheckMax: 2 * time.Minute},
		LossRedial: path.LossRedial{Off: true, MinWait: 5 * time.Minute, MaxPerHour: 2},
	}}
	c := WorkerConfig{Keys: s.a, Trust: s.trust(), Map: s.build(t, 3), Interface: "tp0",
		LinkOptions:      links,
		TransportOptions: map[string]json.RawMessage{"reality": json.RawMessage(`{"connect_timeout":"3s"}`), "udp": json.RawMessage(`{}`)}, DNS: true, DNSUpstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53"), netip.MustParseAddrPort("[2001:db8::53]:5353")}, EgressInterface: true}
	b, err := c.Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeWorkerConfig(b)
	if err != nil {
		t.Fatal(err)
	}
	if !got.sameNode(c) || !bytes.Equal(got.Map, c.Map) || got.Interface != "tp0" ||
		!reflect.DeepEqual(got.LinkOptions, links) || !got.DNS || !got.EgressInterface || !slices.Equal(got.DNSUpstreams, c.DNSUpstreams) ||
		!reflect.DeepEqual(got.TransportOptions, c.TransportOptions) {
		t.Fatalf("round trip: %v", got)
	}
	other := c
	other.Keys = s.b
	if other.sameNode(c) {
		t.Fatal("another node's keys count as the same node")
	}
	for _, bad := range []string{`{"version":1}`, `{"version":2,"node-id":"00"}`, `not json`} {
		if _, err := DecodeWorkerConfig([]byte(bad)); err == nil {
			t.Fatalf("decoded %s", bad)
		}
	}
	if _, err := DecodeWorkerConfig(bytes.Replace(b, []byte(hex.EncodeToString(s.a.Map[:])), []byte("zz"), 1)); err == nil ||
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
	if takeMap(m, env, slog.New(slog.NewTextHandler(&logs, nil)), r) || m.Map().Header().Version != 1 || r.mapsRefused != 1 {
		t.Errorf("a running node took the map: it holds version %d, %d refused", m.Map().Header().Version, r.mapsRefused)
	}
	if !strings.Contains(logs.String(), refused) || strings.Contains(logs.String(), advice) {
		t.Errorf("while running:\n%s", &logs)
	}
}
