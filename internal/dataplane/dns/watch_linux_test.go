//go:build linux && !android

package dns

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Signals not yet received merge: the merged one is a rename only if
// every change was, so a creation after a rename is never taken for a
// complete file.
func TestWatchSignalsMergeAsARenameOnlyIfEveryChangeWas(t *testing.T) {
	for _, tc := range []struct {
		sent []bool
		want bool
	}{
		{[]bool{true}, true},
		{[]bool{false}, false},
		{[]bool{true, true}, true},
		{[]bool{true, false}, false},
		{[]bool{false, true}, false},
	} {
		ch := make(chan bool, 1)
		for _, renamed := range tc.sent {
			signal(ch, renamed)
		}
		if got := <-ch; got != tc.want {
			t.Errorf("sent %v: received %t, want %t", tc.sent, got, tc.want)
		}
		select {
		case extra := <-ch:
			t.Errorf("sent %v: a second signal %t", tc.sent, extra)
		default:
		}
	}
}

// What the kernel raises for each way of writing a file, as the resolv.conf
// tests under a fake clock assume it: a file renamed in is true, anything
// else false, and another file's change nothing.
func TestWatchFileSignals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	start, closeWatch := watchFile(path)
	defer closeWatch()
	changes := start(0)
	if changes == nil {
		t.Fatal("the directory can't be watched")
	}
	var f *os.File
	for _, step := range []struct {
		name    string
		write   func()
		renamed bool
	}{
		{"truncate and close", func() { truncateFile(t, path) }, false},
		{"append and close", func() { appendFile(t, path, "x\n") }, false},
		{"another file, then a rename", func() {
			overwriteInPlace(t, path+".other", "x")
			writeFileAtomic(t, path, "y\n")
		}, true},
		{"create, still open", func() { f = createAnew(t, path) }, false},
		{"write and close", func() { finishWrite(t, f) }, false},
	} {
		step.write()
		select {
		case renamed := <-changes:
			if renamed != step.renamed {
				t.Errorf("%s: signalled %t, want %t", step.name, renamed, step.renamed)
			}
		case <-time.After(time.Minute):
			t.Fatalf("%s: no signal", step.name)
		}
	}
}

// The changes before the start are one signal, never a rename, or none if
// they are only the caller's own.
func TestWatchFileSignalsWhatCameBeforeTheStart(t *testing.T) {
	for _, tc := range []struct{ changes, own int }{{0, 0}, {1, 1}, {1, 0}, {2, 1}} {
		path := filepath.Join(t.TempDir(), "resolv.conf")
		start, closeWatch := watchFile(path)
		for range tc.changes {
			writeFileAtomic(t, path, "x\n")
			overwriteInPlace(t, path+".other", "") // keeps the kernel from merging the events
		}
		select {
		case renamed := <-start(tc.own):
			if tc.changes <= tc.own || renamed {
				t.Errorf("%d changes, %d own: signalled %t", tc.changes, tc.own, renamed)
			}
		default:
			if tc.changes > tc.own {
				t.Errorf("%d changes, %d own: no signal", tc.changes, tc.own)
			}
		}
		closeWatch()
	}
}
