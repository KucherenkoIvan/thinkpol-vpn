package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAReportGoesToTheFirstFolderThatTakesIt(t *testing.T) {
	home, noFolder := t.TempDir(), filepath.Join(t.TempDir(), "Desktop")
	seen := map[string]bool{}
	// Two in one second are two files.
	for _, text := range []string{"one", "two", "three"} {
		path, err := saveReport([]byte(text), "report", "", noFolder, home, t.TempDir())
		if err != nil || filepath.Dir(path) != home || seen[path] {
			t.Fatalf("saved at %q, %v", path, err)
		}
		seen[path] = true
		if got, err := os.ReadFile(path); err != nil || string(got) != text {
			t.Errorf("%s has %q, %v", path, got, err)
		}
	}
	if path, err := saveReport([]byte("x"), "report", noFolder); err == nil {
		t.Errorf("no folder took it, and it is at %q", path)
	}
}

func TestTheSavedReportIsWhereItSays(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home) // Windows and Linux ask the system for the desktop
	code, stdout, stderr := runCLI(t, "report", "-save", "-socket", filepath.Join(home, "none.sock"))
	path := strings.TrimSpace(stdout)
	if code != exitOK || path == "" {
		t.Fatalf("exit %d, %q\n%s", code, stdout, stderr)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	if text, err := os.ReadFile(path); err != nil || !strings.Contains(string(text), "service: ") {
		t.Errorf("%s: %q, %v", path, text, err)
	}
}
