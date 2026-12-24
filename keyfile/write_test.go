package keyfile

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Every node is random, its id too, and its WireGuard key is clamped.
func TestNodeKeysAreRandom(t *testing.T) {
	m, err := NewNodeKeys(nil)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := NewNodeKeys(nil)
	if m.ID == n.ID || m.ID.IsZero() || m.Map == n.Map || m.WireGuard == n.WireGuard {
		t.Fatal("two nodes share values")
	}
	if m.WireGuard[0]&7 != 0 || m.WireGuard[31]&0x80 != 0 || m.WireGuard[31]&0x40 == 0 {
		t.Fatal("WireGuard private key not clamped")
	}
}

// A node's files hold exactly their fields, in order, each value typed with its
// field's prefix, and nobody but the owner reads them: a node takes no others.
func TestANodesFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	if _, err := GenerateNodes(dir, []string{"n"}); err != nil {
		t.Fatal(err)
	}
	for name, layout := range map[string]File{"n.key": NodeKey(), "n.pub": NodePublic()} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		fields := layout.Fields()
		if len(lines) != len(fields)+1 || !strings.HasPrefix(lines[0], "# ") {
			t.Fatalf("%s:\n%s", name, data)
		}
		for i, f := range fields {
			if want := f.Name + `: "` + f.Prefix; !strings.HasPrefix(lines[i+1], want) || len(lines[i+1]) <= len(want)+1 {
				t.Errorf("%s line %d: %q, want %s<value>", name, i+2, lines[i+1], want)
			}
		}
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, want 0600", name, fi.Mode().Perm())
		}
	}
}

// Making keys writes all the files or none, and never replaces one.
func TestKeysAreAllOrNothing(t *testing.T) {
	dir := t.TempDir()
	if _, err := GenerateNodes(dir, []string{"b"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, "b.key"))
	if err != nil {
		t.Fatal(err)
	}
	for _, names := range [][]string{
		{},                // nobody
		{"a", "b", "c"},   // b exists
		{"a", "c", "a"},   // a twice
		{"a", "../c"},     // a path
		{"a", "recovery"}, // a space file
		{"a", "C"},        // not a name
	} {
		if _, err := GenerateNodes(dir, names); err == nil {
			t.Errorf("%v accepted", names)
		}
	}
	// The second file can't be written: the first goes too.
	first := Contents{Path: filepath.Join(dir, "a.pub"), Layout: NodePublic(), Values: map[Field]string{NodeID(): "1", MapPublicKey(): "2", WireGuardPublicKey(): "3"}}
	second := Contents{Path: filepath.Join(dir, "a.key"), Layout: NodeKey(), Values: first.Values}
	if err := Write(first, second); err == nil {
		t.Error("written with another file's values")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("left behind: %v", entries)
	}
	if after, err := os.ReadFile(filepath.Join(dir, "b.key")); err != nil || !bytes.Equal(after, before) {
		t.Errorf("b.key replaced: %v", err)
	}
}
