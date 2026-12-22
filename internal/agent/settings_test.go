package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// configDir is a node's tree (located) holding only file as its config.json, or
// nothing (nil).
func configDir(t *testing.T, file []byte) string {
	t.Helper()
	root := filepath.Join(trusteddirtest.TempDir(t), "node")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if file != nil {
		withConfig(t, root, string(file))
	}
	return root
}
