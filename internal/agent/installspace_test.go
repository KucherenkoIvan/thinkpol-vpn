package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// What was put in place is what up takes, and files that don't belong together
// replace none of it.
func TestInstallSpace(t *testing.T) {
	s := newTestSpace(t)
	from := filepath.Join(located(s.nodeDir(t, s.b, 1)).DataDir, SpaceDir)
	cfg := located(filepath.Join(trusteddirtest.TempDir(t), "thinkpol"))
	if err := InstallSpace(cfg, from); err != nil {
		t.Fatal(err)
	}
	if st, err := LoadState(cfg); err != nil || st.Map.Header().Version != 1 {
		t.Fatalf("what was placed: %v", err)
	}

	stranger := newTestSpace(t)
	writeFile(t, filepath.Join(from, MapFileName), stranger.build(t, 2), 0o600)
	if err := InstallSpace(cfg, from); err == nil {
		t.Error("another space's map was taken")
	}
	writeFile(t, filepath.Join(from, MapFileName), s.buildWithout(t, 2, s.b), 0o600)
	if err := InstallSpace(cfg, from); err == nil {
		t.Error("a map without this node was taken")
	}
	if err := os.Remove(filepath.Join(from, MapFileName)); err != nil {
		t.Fatal(err)
	}
	if err := InstallSpace(cfg, from); err == nil {
		t.Error("a folder without a map was taken")
	}
	if st, err := LoadState(cfg); err != nil || st.Map.Header().Version != 1 {
		t.Errorf("after the refusals: %v", err)
	}

	writeFile(t, filepath.Join(from, MapFileName), s.build(t, 3), 0o600)
	if err := InstallSpace(cfg, from); err != nil {
		t.Fatal(err)
	}
	if st, err := LoadState(cfg); err != nil || st.Map.Header().Version != 3 {
		t.Errorf("a newer map: %v", err)
	}
}
