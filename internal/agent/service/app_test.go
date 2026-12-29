//go:build linux || darwin

package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

// An elevated install takes the app from a folder where others may write.
func TestOnlyTheAppsOwnFilesAreInstalled(t *testing.T) {
	was := appDir
	appDir = "/Programs/thinkpol/app"
	t.Cleanup(func() { appDir = was })

	for _, tc := range []struct {
		name string
		do   func(dir string, a *App)
		ok   bool
	}{
		{"as it came", func(string, *App) {}, true},
		{"a library replaced", func(dir string, _ *App) { put(t, dir, "sub/ui.dll", "evil") }, false},
		{"the app replaced", func(dir string, _ *App) { put(t, dir, appProgram, "evil") }, false},
		{"a list to fit", func(dir string, _ *App) {
			put(t, dir, "sub/ui.dll", "evil")
			put(t, dir, appList, sum("evil")+"  sub/ui.dll\n")
		}, false},
		{"the app not in the list", func(dir string, a *App) {
			list := sum("the service") + "  " + filepath.Base(BinaryPath) + "\n"
			put(t, dir, appList, list)
			a.List = sum(list)
		}, false},
		{"the service replaced", func(dir string, _ *App) { put(t, dir, filepath.Base(BinaryPath), "evil") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost(t)
			in, _ := h.installer(SCM{})
			dir := filepath.Join(t.TempDir(), "unpacked")
			list := sum("ui") + "  sub/ui.dll\n" + sum("the service") + "  " + filepath.Base(BinaryPath) + "\n" +
				sum("app") + "  " + appProgram + "\n"
			put(t, dir, appList, list)
			put(t, dir, "sub/ui.dll", "ui")
			put(t, dir, filepath.Base(BinaryPath), "the service")
			put(t, dir, "evil.dll", "evil")
			put(t, dir, appProgram, "app")
			a := App{Dir: dir, List: sum(list)}
			tc.do(dir, &a)
			err := in.Install(context.Background(), Options{App: a})
			if (err == nil) != tc.ok {
				t.Fatalf("installed: %v", err)
			}
			if !tc.ok {
				if h.service != nil {
					t.Fatal("the service was installed all the same")
				}
				return
			}
			at := func(name string) string { return filepath.Join(in.path(appDir), name) }
			for name, want := range map[string]string{appProgram: "app", "sub/ui.dll": "ui"} {
				if got, err := os.ReadFile(at(name)); string(got) != want {
					t.Errorf("%s is %q, %v", name, got, err)
				}
			}
			// Not what is in the running program's place by now.
			if got, err := os.ReadFile(in.path(BinaryPath)); string(got) != "the service" {
				t.Errorf("the service is %q, %v", got, err)
			}
			if _, err := os.Lstat(at("evil.dll")); err == nil {
				t.Error("a file that isn't in the list was installed")
			}
			if err := in.Uninstall(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{appProgram, "sub/ui.dll"} {
				if _, err := os.Lstat(at(name)); err == nil {
					t.Errorf("%s is left after the uninstall", name)
				}
			}
		})
	}
}

func TestAnUninstallKeepsTheSpacesUnlessTheyGoToo(t *testing.T) {
	h := newFakeHost(t)
	in, _ := h.installer(SCM{})
	if err := in.Install(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
	put(t, in.path(agent.DefaultDataDir), "space/node.key", "key")
	if err := in.Uninstall(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	_, group := h.groups[Group]
	if _, err := os.Lstat(filepath.Join(in.path(agent.DefaultDataDir), "space/node.key")); err != nil || !group {
		t.Fatalf("the key: %v, the group is there: %v", err, group)
	}
	if err := in.RemoveSpaces(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, group = h.groups[Group]
	if _, err := os.Lstat(in.path(agent.DefaultDataDir)); err == nil || group {
		t.Fatalf("the files: %v, the group is there: %v", err, group)
	}
}

// The app loads libraries from its folder, so none of another version may stay there.
func TestTheNextInstallRepairsTheAppsFolder(t *testing.T) {
	was := appDir
	appDir = "/Programs/thinkpol/app"
	t.Cleanup(func() { appDir = was })
	h := newFakeHost(t)
	in, _ := h.installer(SCM{})
	version := func(v string, names ...string) App {
		dir, list := t.TempDir(), ""
		for _, name := range append(names, filepath.Base(BinaryPath), appProgram) {
			put(t, dir, name, v)
			list += sum(v) + "  " + name + "\n"
		}
		put(t, dir, appList, list)
		return App{Dir: dir, List: sum(list)}
	}
	installed := func() map[string]string {
		files := map[string]string{}
		root := in.path(appDir)
		if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			name, _ := filepath.Rel(root, path)
			files[name] = string(data)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return files
	}
	ctx := context.Background()
	if err := in.Install(ctx, Options{App: version("old", "a.dll", "sub/b.dll", "sub/gone.dll")}); err != nil {
		t.Fatal(err)
	}
	next := version("new", "a.dll", "sub/b.dll", "c.dll")
	broken, done := in, 0
	broken.rename = func(from, to string) error {
		if strings.HasPrefix(to, in.path(appDir)) {
			if done == 2 {
				return errors.New("the disk is full")
			}
			done++
		}
		return in.osRename(from, to)
	}
	if err := broken.Install(ctx, Options{App: next}); err == nil {
		t.Fatal("no error halfway")
	}
	if got := slices.Collect(maps.Values(installed())); !slices.Contains(got, "new") || !slices.Contains(got, "old") {
		t.Fatalf("not halfway: %v", got)
	}
	if h.service.State != scmRunning {
		t.Error("the service was stopped")
	}
	if err := in.Install(ctx, Options{App: next}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{appProgram: "new", "a.dll": "new", "sub/b.dll": "new", "c.dll": "new"}
	if got := installed(); !maps.Equal(got, want) {
		t.Errorf("the next install leaves %v, want %v", got, want)
	}
}

func sum(data string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(data))) }

func put(t *testing.T, dir, name, data string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}
