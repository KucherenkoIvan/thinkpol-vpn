package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestAReportsNameSaysTheMachineAndNoAddress(t *testing.T) {
	now := time.Date(2026, 12, 29, 20, 41, 31, 0, time.UTC)
	for host, want := range map[string]string{
		"anns-laptop":                "thinkpol-report-anns-laptop-2026-12-29-204131",
		"anns-laptop.example.net":    "thinkpol-report-anns-laptop-2026-12-29-204131",
		"host-192-0-2-1.example.net": "thinkpol-report-host--2026-12-29-204131",
		"192.0.2.1":                  "thinkpol-report-192-2026-12-29-204131",
		`..\a/b`:                     "thinkpol-report--2026-12-29-204131",
		"Анин ноутбук":               "thinkpol-report-Анинноутбук-2026-12-29-204131",
	} {
		if got := reportName(host, now); got != want {
			t.Errorf("%q: %q, want %q", host, got, want)
		}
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
