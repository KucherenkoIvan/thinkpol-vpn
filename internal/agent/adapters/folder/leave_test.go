package folder

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// leftFiles is a node's folder with everything a node may have, and its lists.
func leftFiles(t *testing.T) (f Folder, lists string) {
	t.Helper()
	f = newFolder(t)
	s := newSpace(t)
	lists = filepath.Join(filepath.Dir(f.Data), "cache", "blobs")
	if err := errors.Join(f.Save(s), storedChoices(t, f).Change(domain.Choices{Exit: new("exit2")}),
		f.SaveJoinRecord(domain.JoinRecord{JoinRequest: domain.JoinRequest{Link: "a link"}, JoinKeys: domain.JoinKeys{Map: s.Keys.Map, WireGuard: s.Keys.WireGuard}})); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(f.space(), P2PFile), filepath.Join(f.Seeds(), "a list"), filepath.Join(f.Data, ".join.json.new"), filepath.Join(lists, "a list")} {
		writeFile(t, path, []byte("of the space"), 0o600)
	}
	return f, lists
}

func files(t *testing.T, root string) (paths []string) {
	t.Helper()
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			paths = append(paths, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return paths
}

// Forget removes one after the other: whatever is gone as a crash comes, the machine is in no
// space, and the next start removes the rest.
func TestACrashWhileLeavingEndsOutsideTheSpace(t *testing.T) {
	steps := []string{filepath.Join(LeftDir, NodeKeyFile), filepath.Join(LeftDir, TrustFile), filepath.Join(LeftDir, MapFileName), PreferencesFile, JoinFile, "../cache/blobs"}
	for gone := range 1 << len(steps) {
		f, lists := leftFiles(t)
		if f.Forget(lists) != nil || f.OutsideSpace() {
			t.Fatal("a node forgets its space before it left")
		}
		if _, err := f.Load(lists); err != nil {
			t.Fatalf("before leaving: %v", err)
		}
		if err := f.Leave(); err != nil {
			t.Fatal(err)
		}
		for i, step := range steps {
			if gone&(1<<i) != 0 {
				if err := os.RemoveAll(filepath.Join(f.Data, step)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if !f.OutsideSpace() {
			t.Fatalf("%b: still in the space", gone)
		}
		if err := f.Forget(lists); err != nil {
			t.Fatal(err)
		}
		if left := files(t, filepath.Dir(f.Data)); len(left) != 0 || !f.OutsideSpace() {
			t.Fatalf("%b: left on the disk: %q", gone, left)
		}
	}
}

// What can't be removed is tried again at the next start.
func TestForgettingGoesOnUntilAllIsGone(t *testing.T) {
	f, lists := leftFiles(t)
	if err := f.Leave(); err != nil {
		t.Fatal(err)
	}
	if err := f.Forget(filepath.Join(lists, "a list", "under a file")); err == nil {
		t.Fatal("nothing failed")
	}
	if err := f.Forget(lists); err != nil {
		t.Fatal(err)
	}
	if left := files(t, filepath.Dir(f.Data)); len(left) != 0 {
		t.Errorf("left on the disk: %q", left)
	}
}

// After a crash somebody put a space's files back by hand, which makes the machine a node.
func TestLeavingOverWhatACrashLeft(t *testing.T) {
	f, lists := leftFiles(t)
	if err := errors.Join(f.Leave(), f.Save(newSpace(t)), f.Leave(), f.Forget(lists)); err != nil {
		t.Fatal(err)
	}
	if left := files(t, filepath.Dir(f.Data)); len(left) != 0 {
		t.Errorf("left on the disk: %q", left)
	}
}
