//go:build linux || darwin

package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// An elevated install takes the app from a folder where others may write.
func TestOnlyTheAppsOwnFilesAreInstalled(t *testing.T) {
	was := appDir
	appDir = "/Programs/thinkpol/app"
	t.Cleanup(func() { appDir = was })
	sum := func(data string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(data))) }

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
		{"a file outside", func(dir string, a *App) {
			put(t, dir, "../ui.dll", "ui")
			list := sum("ui") + "  ../ui.dll\n"
			put(t, dir, appList, list)
			a.List = sum(list)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost(t)
			in, _ := h.installer(SCM{})
			dir := filepath.Join(t.TempDir(), "unpacked")
			list := sum("ui") + "  sub/ui.dll\n" + sum("the service") + "  " + filepath.Base(BinaryPath) + "\n"
			put(t, dir, appList, list)
			put(t, dir, "sub/ui.dll", "ui")
			put(t, dir, "evil.dll", "evil")
			put(t, dir, appProgram, "app")
			a := App{Dir: dir, List: sum(list), Program: sum("app")}
			tc.do(dir, &a)
			err := in.Install(context.Background(), Options{App: &a})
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
