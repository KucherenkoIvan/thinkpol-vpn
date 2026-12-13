package agent

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

func TestLoadStateOpensTheNodesSection(t *testing.T) {
	s := newTestSpace(t)
	dir := s.stateDir(t, s.b, 7)
	st, err := LoadState(dir, filepath.Join(dir, MapFileName))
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

func TestLoadStateReportsUnexpectedEntries(t *testing.T) {
	s := newTestSpace(t)
	dir := s.stateDir(t, s.b, 1)
	writeFile(t, filepath.Join(dir, "notes.txt"), []byte("x"), 0o600)
	// A device's crash trace is the node's: not reported.
	writeFile(t, filepath.Join(dir, CrashTraceFile), []byte("panic: boom\n"), 0o600)
	st, err := LoadState(dir, filepath.Join(dir, MapFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Unexpected, []string{"notes.txt"}) {
		t.Fatalf("unexpected %v", st.Unexpected)
	}
}

func TestLoadStateRefuses(t *testing.T) {
	other := newTestSpace(t)
	for _, tc := range []struct {
		name   string
		unix   bool // a mode check, skipped on Windows
		mutate func(t *testing.T, s *testSpace, dir string)
		want   string
	}{
		{"no key file", false, func(t *testing.T, _ *testSpace, dir string) { remove(t, dir, NodeKeyFile) }, "node.key"},
		{"no trust", false, func(t *testing.T, _ *testSpace, dir string) { remove(t, dir, TrustFile) }, "space.pub"},
		{"no map", false, func(t *testing.T, _ *testSpace, dir string) { remove(t, dir, MapFileName) }, "map.bin"},
		{"a key file others can read", true, func(t *testing.T, _ *testSpace, dir string) {
			chmod(t, filepath.Join(dir, NodeKeyFile), 0o640)
		}, "chmod 600"},
		{"a state directory others can write", true, func(t *testing.T, _ *testSpace, dir string) { chmod(t, dir, 0o770) }, "chmod go-w"},
		{"a trust file others can write", true, func(t *testing.T, _ *testSpace, dir string) {
			chmod(t, filepath.Join(dir, TrustFile), 0o666)
		}, "chmod go-w"},
		{"the space's signing key", false, func(t *testing.T, _ *testSpace, dir string) {
			writeFile(t, filepath.Join(dir, "space.key"), []byte("x"), 0o600)
		}, "no place on a node"},
		{"the space's recovery key", false, func(t *testing.T, _ *testSpace, dir string) {
			writeFile(t, filepath.Join(dir, "recovery.key"), []byte("x"), 0o600)
		}, "no place on a node"},
		{"a map signed by another key", false, func(t *testing.T, _ *testSpace, dir string) {
			writeFile(t, filepath.Join(dir, TrustFile), []byte(trustFile(netmap.Trust{
				SpaceID: other.id, SigningKey: other.signing.Public().(ed25519.PublicKey), RecoveryKey: other.recovery,
			})), 0o644)
		}, "not a valid map"},
		{"a tampered map", false, func(t *testing.T, s *testSpace, dir string) {
			env := s.build(t, 1)
			env[len(env)-1] ^= 1
			writeFile(t, filepath.Join(dir, MapFileName), env, 0o644)
		}, "not a valid map"},
		{"another node's id", false, func(t *testing.T, s *testSpace, dir string) {
			k := s.b
			k.ID = s.a.ID
			writeFile(t, filepath.Join(dir, NodeKeyFile), []byte(nodeKeyFile(k)), 0o600)
		}, "the key file says"},
		{"a map too large", false, func(t *testing.T, _ *testSpace, dir string) {
			writeFile(t, filepath.Join(dir, MapFileName), make([]byte, netmap.MaxEnvelopeSize+1), 0o644)
		}, "larger than 16777216 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unix && runtime.GOOS == "windows" {
				t.Skip("no modes on Windows")
			}
			s := newTestSpace(t)
			dir := s.stateDir(t, s.b, 1)
			tc.mutate(t, s, dir)
			_, err := LoadState(dir, filepath.Join(dir, MapFileName))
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

func chmod(t *testing.T, path string, perm os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

func TestKeyFilesParse(t *testing.T) {
	k := NodeKeys{ID: netmap.NodeID{1, 2, 3}, Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	got, err := parseNodeKeys("node.key", []byte(nodeKeyFile(k)))
	if err != nil || got != k {
		t.Fatalf("got %v, %v", got, err)
	}
	// Unquoted values read the same.
	plain := strings.ReplaceAll(nodeKeyFile(k), `"`, "")
	if got, err := parseNodeKeys("node.key", []byte(plain)); err != nil || got != k {
		t.Fatalf("unquoted: %v, %v", got, err)
	}
	mapHex := hex.EncodeToString(k.Map[:])
	for _, tc := range []struct{ name, file, want string }{
		{"unknown field", nodeKeyFile(k) + "extra: \"1\"\n", `node.key:5: unknown field "extra"`},
		{"twice", nodeKeyFile(k) + "node-id: \"tpnid:01\"\n", "node.key:5: node-id given twice"},
		{"missing", strings.Replace(nodeKeyFile(k), "map-private-key", "# map-private-key", 1), "map-private-key is missing"},
		{"not a field", nodeKeyFile(k) + "junk\n", "node.key:5: not a `field: value` line"},
		{"bad key", strings.Replace(nodeKeyFile(k), mapHex, mapHex[2:], 1), "map-private-key: must be 32 hex bytes"},
		{"zero id", strings.Replace(nodeKeyFile(k), k.ID.String(), netmap.NodeID{}.String(), 1), "node-id is zero"},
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
	prefixes := []string{"", "tpnid:", "tpmapsk:", "tpmappk:", "tpwgsk:", "tpwgpk:", "tpsid:", "tpsignsk:", "tpsignpk:", "tprecsk:", "tprecpk:"}
	for _, file := range []struct {
		name, text string
		fields     map[string]string // field: its prefix
		parse      func([]byte) error
	}{
		{"node.key", nodeKeyFile(k), map[string]string{"node-id": "tpnid:", "map-private-key": "tpmapsk:", "wireguard-private-key": "tpwgsk:"},
			func(b []byte) error { _, err := parseNodeKeys("node.key", b); return err }},
		{"space.pub", trustFile(tr), map[string]string{"space-id": "tpsid:", "signing-public-key": "tpsignpk:", "recovery-public-key": "tprecpk:"},
			func(b []byte) error { _, err := parseTrust("space.pub", b); return err }},
	} {
		if err := file.parse([]byte(file.text)); err != nil {
			t.Fatalf("%s as written: %v", file.name, err)
		}
		for field, prefix := range file.fields {
			typed := field + `: "` + prefix
			if !strings.Contains(file.text, typed) {
				t.Fatalf("%s has no %s", file.name, typed)
			}
			for _, other := range prefixes {
				if other == prefix {
					continue
				}
				err := file.parse([]byte(strings.Replace(file.text, typed, field+`: "`+other, 1)))
				if err == nil || !strings.Contains(err.Error(), field+": ") {
					t.Errorf("%s with %s typed %q: %v", file.name, field, other, err)
				} else if strings.Contains(err.Error(), hex.EncodeToString(k.Map[:])) || strings.Contains(err.Error(), hex.EncodeToString(k.WireGuard[:])) {
					t.Errorf("the error quotes a private key: %v", err)
				}
			}
		}
	}
}

// A node.key or space.pub from before typed values is refused at its
// first renamed field, saying what to write instead.
func TestKeyFilesRefuseTheOldFormat(t *testing.T) {
	k := NodeKeys{ID: netmap.NodeID{1, 2, 3}, Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	tr := newTestSpace(t).trust()
	oldKey := fmt.Sprintf("# Keys of node x: private, only x gets this file\nnode-id: %q\nmap-key: %q\nwireguard-key: %q\n",
		k.ID.String(), hex.EncodeToString(k.Map[:]), hex.EncodeToString(k.WireGuard[:]))
	oldTrust := fmt.Sprintf("# Space public keys: every node verifies its maps with them\nspace-id: %q\nsigning-key: %q\nrecovery-key: %q\n",
		tr.SpaceID.String(), hex.EncodeToString(tr.SigningKey), hex.EncodeToString(tr.RecoveryKey))
	if _, err := parseNodeKeys("node.key", []byte(oldKey)); err == nil ||
		!strings.Contains(err.Error(), "node.key:3: map-key is the old name of map-private-key") || !strings.Contains(err.Error(), "thinkpol dev keygen") {
		t.Errorf("old node.key: %v", err)
	}
	if _, err := parseTrust("space.pub", []byte(oldTrust)); err == nil ||
		!strings.Contains(err.Error(), "space.pub:3: signing-key is the old name of signing-public-key") {
		t.Errorf("old space.pub: %v", err)
	}
	// With only the names fixed, the bare hex is still refused.
	renamed := strings.NewReplacer("map-key", "map-private-key", "wireguard-key", "wireguard-private-key").Replace(oldKey)
	if _, err := parseNodeKeys("node.key", []byte(renamed)); err == nil || !strings.Contains(err.Error(), "node.key:2: node-id: must start with tpnid:") {
		t.Errorf("untyped node.key: %v", err)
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
	redial := path.LossRedial{Off: true, Threshold: 0.025, MinWait: 5 * time.Minute, MaxPerHour: 2}
	c := WorkerConfig{Keys: s.a, Trust: s.trust(), Map: s.build(t, 3), Interface: "tp0", LinkMTU: 1400,
		LossRedial: redial, ConnectTimeout: 3 * time.Second, NotSentLowat: 65536, NotSentAuto: true, DNS: true, DNSUpstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53"), netip.MustParseAddrPort("[2001:db8::53]:5353")}}
	b, err := c.Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeWorkerConfig(b)
	if err != nil {
		t.Fatal(err)
	}
	if !got.sameNode(c) || !bytes.Equal(got.Map, c.Map) || got.Interface != "tp0" || got.LinkMTU != 1400 ||
		got.LossRedial != redial || got.ConnectTimeout != 3*time.Second || got.NotSentLowat != 65536 || !got.NotSentAuto || !got.DNS || !slices.Equal(got.DNSUpstreams, c.DNSUpstreams) {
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
