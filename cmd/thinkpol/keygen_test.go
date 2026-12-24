package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// keygen says which files it wrote and never what is in the private one.
func TestKeygen(t *testing.T) {
	keys := filepath.Join(t.TempDir(), "keys")
	out := mustRunCLI(t, "keygen", "-out", keys, "a", "b")
	for _, name := range []string{"a", "b"} {
		if !strings.Contains(out, filepath.Join(keys, name+".key")+"  private") || !strings.Contains(out, filepath.Join(keys, name+".pub")+"  public") {
			t.Errorf("node %s's files aren't named:\n%s", name, out)
		}
	}
	code, stdout, stderr := runCLI(t, "keygen", "-out", keys, "c", "a")
	if code != exitFailure || !strings.Contains(stderr, "never replaced") {
		t.Errorf("a again: exit %d, %s", code, stderr)
	}
	noSecrets(t, keys, out+stdout+stderr)
}
