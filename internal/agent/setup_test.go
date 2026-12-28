package agent

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// A bare machine gets keys of its own, the service takes it without a map, and the map
// that names those keys runs. Keys that are there stay, whatever is run again.
func TestAMachineBecomesANodeBeforeItsFirstMap(t *testing.T) {
	s := newTestSpace(t)
	cfg := located(filepath.Join(trusteddirtest.TempDir(t), "thinkpol"))
	inSpace := filepath.Join(cfg.DataDir, SpaceDir)
	public, err := MakeNodeKeys(cfg, publicFile(t, s))
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(filepath.Join(inSpace, NodeKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	there, err := folder.ReadHanded(inSpace)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("keys without a map: %v", err)
	}
	s.a = there.Keys
	if !bytes.Contains(public, []byte(s.a.Map.Public().String())) || bytes.Contains(public, []byte("private-key")) {
		t.Errorf("the public file:\n%s", public)
	}

	closedOff, _, err := PrepareService(cfg, initFlags(t, nil, "-isolation", "supervisor", "-allow", "ingress", "-transports", "udp"))
	if err != nil || !closedOff || !AwaitsMap(cfg) {
		t.Fatalf("the service without a map: closed off %v, awaits it %v, %v", closedOff, AwaitsMap(cfg), err)
	}

	again, err := MakeNodeKeys(cfg, publicFile(t, s))
	if err != nil || !bytes.Equal(again, public) {
		t.Errorf("again: %v, other keys %v", err, !bytes.Equal(again, public))
	}
	if _, err := MakeNodeKeys(cfg, publicFile(t, newTestSpace(t))); err == nil {
		t.Error("a node of one space was made another's")
	}
	if now, err := os.ReadFile(filepath.Join(inSpace, NodeKeyFile)); err != nil || !bytes.Equal(now, key) {
		t.Errorf("the key changed: %v", err)
	}

	writeFile(t, cfg.MapPath(), s.build(t, 1), 0o600)
	if st, err := LoadState(cfg); err != nil || st.Section.Node.ID != s.a.ID || AwaitsMap(cfg) {
		t.Errorf("with its map: the section of %v, awaits it %v, %v", st.Section.Node.ID, AwaitsMap(cfg), err)
	}
}

func publicFile(t *testing.T, s *testSpace) []byte {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(located(s.nodeDir(t, s.a, 1)).DataDir, SpaceDir, TrustFile))
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// Without its keys, or with a broken one, there is nothing to wait for.
func TestOnlyANodeWithItsKeysAwaitsAMap(t *testing.T) {
	s := newTestSpace(t)
	for _, broken := range []string{NodeKeyFile, TrustFile} {
		cfg := located(withConfig(t, s.nodeDir(t, s.a, 1), `{"isolation": "supervisor", "transports": {"udp": {}}}`))
		if err := errors.Join(os.Remove(cfg.MapPath()), os.WriteFile(filepath.Join(cfg.DataDir, SpaceDir, broken), []byte("nothing"), 0o600)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := PrepareService(cfg, nil); err == nil {
			t.Errorf("a broken %s was taken", broken)
		}
		if err := os.Remove(filepath.Join(cfg.DataDir, SpaceDir, broken)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := PrepareService(cfg, nil); err == nil || AwaitsMap(cfg) {
			t.Errorf("without %s: %v, awaits a map %v", broken, err, AwaitsMap(cfg))
		}
	}
}

func TestAllowInConfigChangesNothingElse(t *testing.T) {
	root := withConfig(t, trusteddirtest.TempDir(t), `{"isolation": "supervisor", "relay": {}, "egress": {"interface": "wg9"}, "log_level": "debug", "transports": {"udp": {}}}`)
	cfg := located(root)
	for _, tc := range []struct{ list, want string }{
		{"", "egress,relay"},
		{"egress,ingress", "egress,ingress"},
		{"", "egress,ingress"},
		{"+relay", "egress,ingress,relay"},
		{"+ingress,relay", "egress,ingress,relay"},
		{"none", "none"},
	} {
		if got, err := AllowInConfig(cfg.ConfigPath, tc.list); err != nil || got != tc.want {
			t.Errorf("allow %q: %q, %v, want %q", tc.list, got, err, tc.want)
		}
		now, err := readOwnerSettings(cfg)
		if err != nil || now.LogLevel != "debug" || now.Isolation != "supervisor" {
			t.Fatalf("after %q: %+v, %v", tc.list, now, err)
		}
		if strings.Contains(tc.want, "egress") != (now.EgressInterface == "wg9") {
			t.Errorf("after %q the egress interface is %q", tc.list, now.EgressInterface)
		}
	}
	if now, err := os.ReadFile(cfg.ConfigPath); err != nil || strings.Contains(string(now), "idle_check") {
		t.Errorf("keys were added: %v\n%s", err, now)
	}
	for _, wrong := range []string{"relay,lan", "+none", "+", "ingress,+relay"} {
		if _, err := AllowInConfig(cfg.ConfigPath, wrong); err == nil {
			t.Errorf("%q was taken", wrong)
		}
	}
	member := located(withConfig(t, trusteddirtest.TempDir(t), `{"mode": "lan", "transports": {"udp": {}}}`))
	if got, err := AllowInConfig(member.ConfigPath, "ingress,relay"); err != nil || got != "ingress,relay" {
		t.Errorf("a member's node: %q, %v", got, err)
	}
	if now, err := readOwnerSettings(member); err != nil || !now.Allowed.Ingress || !now.Allowed.Relay {
		t.Errorf("a member's node after it: %+v, %v", now, err)
	}
	if got, err := AllowInConfig(member.ConfigPath, ""); err != nil || got != "lan" {
		t.Errorf("a member's node: %q, %v", got, err)
	}
	if _, err := AllowInConfig(member.ConfigPath, "egress"); err == nil {
		t.Error("a member's node was allowed egress")
	}
}
