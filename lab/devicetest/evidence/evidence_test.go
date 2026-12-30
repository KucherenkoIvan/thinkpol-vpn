package evidence

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestAFolderPerRunNamedByDateAndPlan(t *testing.T) {
	base := filepath.Join(t.TempDir(), "thinkpol-evidence")
	now := time.Date(2026, 10, 23, 9, 0, 0, 0, time.Local)
	var term bytes.Buffer
	var paths []string
	for range 3 {
		f, err := Create(base, "selftest", now, &term)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, filepath.Base(f.Path))
		_ = f.Close()
	}
	if strings.Join(paths, " ") != "2026-10-23-selftest 2026-10-23-selftest-2 2026-10-23-selftest-3" {
		t.Errorf("folders %v", paths)
	}
	if fi, err := os.Stat(filepath.Join(base, paths[0])); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v %v", fi, err)
	}
}

func TestNoEvidenceInAGitCheckout(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(filepath.Join(repo, "a", "evidence"), "selftest", time.Now(), &bytes.Buffer{}); err == nil {
		t.Fatal("created inside a git checkout")
	}
	if _, err := os.Stat(filepath.Join(repo, "a")); !os.IsNotExist(err) {
		t.Errorf("made something there: %v", err)
	}
}

func TestOneTerminalWithTimestamps(t *testing.T) {
	var term bytes.Buffer
	f, err := Create(t.TempDir(), "selftest", time.Now(), &term)
	if err != nil {
		t.Fatal(err)
	}
	f.Logf("step 1 stock")
	answer, err := f.Ask(bufio.NewReader(strings.NewReader("yes\n")), "Type yes:")
	if err != nil || answer != "yes" {
		t.Fatalf("answer %q %v", answer, err)
	}
	_ = f.Close()
	if !regexp.MustCompile(`(?m)^\d\d:\d\d:\d\d step 1 stock$`).Match(term.Bytes()) ||
		!regexp.MustCompile(`(?m)^\d\d:\d\d:\d\d Type yes: `).Match(term.Bytes()) {
		t.Errorf("terminal:\n%s", term.String())
	}
	log, _ := os.ReadFile(filepath.Join(f.Path, "harness.log"))
	if !regexp.MustCompile(`(?m)^\d{4}-\d\d-\d\dT\S+Z step 1 stock$`).Match(log) || !bytes.Contains(log, []byte(`answered: "yes"`)) {
		t.Errorf("harness.log:\n%s", log)
	}
	if notes, _ := os.ReadFile(filepath.Join(f.Path, "notes.md")); !bytes.Contains(notes, []byte(`Type yes:: "yes"`)) {
		t.Errorf("notes.md: %s", notes)
	}
	f.WriteFile("../out", nil)
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.Path), "out")); err == nil || f.Failed() != 1 {
		t.Errorf("wrote outside the folder: failed %d", f.Failed())
	}
	f.WriteFile("steps/01-stock/a.out", []byte("x"))
	f.WriteFile("steps/01-stock/a.out", []byte("y"))
	if b, _ := os.ReadFile(filepath.Join(f.Path, "steps/01-stock/a.out")); string(b) != "x" || f.Failed() != 2 {
		t.Errorf("replaced a file: %q, failed %d", b, f.Failed())
	}
}

// A write that fails is counted and named in the transcript: "recorded"
// can't be claimed over a missing file.
func TestAFailedWriteIsCountedAndSaid(t *testing.T) {
	var term bytes.Buffer
	f, err := Create(t.TempDir(), "selftest", time.Now(), &term)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if f.WriteFile("a.txt", []byte("1")); f.Failed() != 0 {
		t.Fatalf("a write failed %d", f.Failed())
	}
	f.WriteFile("a.txt", []byte("2"))             // exists already
	f.WriteJSON("b.json", func() {})              // doesn't marshal
	f.AppendJSONL("../c.jsonl", map[string]int{}) // a bad name
	if f.Failed() != 3 || !strings.Contains(term.String(), "evidence: a.txt not written") {
		t.Errorf("failed %d:\n%s", f.Failed(), term.String())
	}
	// The tester's answer goes to notes.md too: that write counts.
	if err := os.Mkdir(filepath.Join(f.Path, "notes.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Ask(bufio.NewReader(strings.NewReader("yes\n")), "Type yes:"); err != nil || f.Failed() != 4 {
		t.Errorf("notes.md unwritable: %v, failed %d", err, f.Failed())
	}
}

// Choose records the choice a line made, never the line: the word, enter,
// not the word, or the end of input.
func TestChooseRecordsOnlyTheChoice(t *testing.T) {
	f, err := Create(t.TempDir(), "selftest", time.Now(), &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ typed, want string }{
		{"yes\n", "yes"}, {"\n", "enter"}, {"  yes  \n", "yes"}, {"pa55word\n", "not yes"}, {"pa55word", "not yes"}, {"", "end of input"},
	} {
		got, err := f.Choose(bufio.NewReader(strings.NewReader(tc.typed)), "Type yes:", "yes")
		if got != tc.want || (err != nil) != (tc.want == "end of input") {
			t.Errorf("%q: %q, %v", tc.typed, got, err)
		}
	}
	_ = f.Close()
	for _, name := range []string{"harness.log", "notes.md"} {
		b, _ := os.ReadFile(filepath.Join(f.Path, name))
		if bytes.Contains(b, []byte("pa55word")) || bytes.Count(b, []byte(": not yes\n")) != 2 || !bytes.Contains(b, []byte(": end of input\n")) {
			t.Errorf("%s:\n%s", name, b)
		}
	}
}
