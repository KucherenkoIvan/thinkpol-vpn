// Package trusteddirtest gives tests directories that trusteddir accepts.
package trusteddirtest

import (
	"os"
	"path/filepath"
	"testing"
)

// TempDir is t.TempDir as trusteddir accepts it: macOS's temporary directories are
// under a symlink (/var), and t.TempDir's mode is 0777 less the umask.
func TempDir(t testing.TB) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}
