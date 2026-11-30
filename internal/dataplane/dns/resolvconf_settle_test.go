package dns

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The tests here write resolv.conf in place, the way busybox udhcpc's
// older script does (`echo -n > $RESOLV_CONF`, then one `echo … >>` per
// line), or through one open file, the way `cat >` does: the half-written
// file is what the watch must not take.

const renewedInPlace = "search lan\nnameserver 192.0.2.7\nnameserver 2001:db8::7\n"

var renewedInPlaceServers = []netip.Addr{netip.MustParseAddr("192.0.2.7"), netip.MustParseAddr("2001:db8::7")}

// truncateFile empties a file in place, as `> file` does.
func truncateFile(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// appendFile appends to a file, opening it again, as `>> file` does.
func appendFile(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(s)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
}

// overwriteInPlace writes s into the file at path through one open with
// O_TRUNC, as `cat > file` does: the same file, not a new one.
func overwriteInPlace(t *testing.T, path, s string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// renewedInPlaceLines are renewedInPlace's lines.
var renewedInPlaceLines = []string{"search lan\n", "nameserver 192.0.2.7\n", "nameserver 2001:db8::7\n"}

// startInPlace manages a resolv.conf holding isp, telling its upstreams
// on told.
func startInPlace(t *testing.T, timing resolvConfTiming) (string, *resolvConf, chan []netip.Addr) {
	t.Helper()
	return startInPlaceFrom(t, isp, timing)
}

// startInPlaceFrom is startInPlace over a resolv.conf holding content.
func startInPlaceFrom(t *testing.T, content string, timing resolvConfTiming) (string, *resolvConf, chan []netip.Addr) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	told := make(chan []netip.Addr, 64)
	c := testSystem
	c.Upstreams = func(a []netip.Addr) { told <- a }
	r, err := setResolvConfTimed(path, "", c, timing)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Restore() })
	return path, r, told
}

// hasChangeEvents skips a test that needs change notifications where
// there are none (the watch only polls there).
func hasChangeEvents(t *testing.T) {
	t.Helper()
	start, closeWatch := watchFile(filepath.Join(t.TempDir(), "x"))
	ch := start(0)
	closeWatch()
	if ch == nil {
		t.Skip("no change notifications here")
	}
}

// managedWith says the file at path is the managed one, with want as its
// original, pointing the OS at the node.
func managedWith(t *testing.T, path, want string) bool {
	t.Helper()
	got := readString(t, path)
	m := parseResolvConf([]byte(got))
	return m.managed && string(m.original) == want && slices.Equal(nameservers([]byte(got)), testSystem.Servers)
}

// takenBackWith waits until the managed file holds want as its original
// and points the OS at the node again.
func takenBackWith(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !managedWith(t, path, want) {
		if time.Now().After(deadline) {
			t.Fatalf("not taken back with %q as the original:\n%s", want, readString(t, path))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// toldOnly says want was told, and nothing else: no half-written file's
// servers before it.
func toldOnly(t *testing.T, told <-chan []netip.Addr, want []netip.Addr) {
	t.Helper()
	var all [][]netip.Addr
	select {
	case got := <-told:
		all = append(all, got)
	case <-time.After(5 * time.Second):
		t.Fatal("told nothing")
	}
	for done := false; !done; {
		select {
		case got := <-told:
			all = append(all, got)
		case <-time.After(200 * time.Millisecond):
			done = true
		}
	}
	for _, got := range all {
		if !slices.Equal(got, want) {
			t.Errorf("told %v, want only %v", all, want)
			return
		}
	}
}

// toldAtLast says want is told, after whatever came before it, and
// nothing different within a while after: the last thing told. It waits
// for want rather than for a quiet spell, which a take-back's slow sync
// between its rename and its tell can outlast.
func toldAtLast(t *testing.T, told <-chan []netip.Addr, want []netip.Addr) {
	t.Helper()
	var all [][]netip.Addr
	for deadline := time.After(5 * time.Second); len(all) == 0 || !slices.Equal(all[len(all)-1], want); {
		select {
		case got := <-told:
			all = append(all, got)
		case <-deadline:
			t.Fatalf("told %v, want %v at last", all, want)
		}
	}
	for {
		select {
		case got := <-told:
			if !slices.Equal(got, want) {
				t.Errorf("told %v after %v, want %v last", got, want, want)
				return
			}
		case <-time.After(200 * time.Millisecond):
			return
		}
	}
}

// restoredTo says Restore puts want back.
func restoredTo(t *testing.T, path string, r *resolvConf, want string) {
	t.Helper()
	if err := r.Restore(); err != nil {
		t.Fatal(err)
	}
	if got := readString(t, path); got != want {
		t.Errorf("restored\n%s\nwant\n%s", got, want)
	}
}

// checkInPlaceRenewal says the node ended with the writer's file as the
// original, told its servers and no half-written file's, reports no
// problem, and puts it back.
func checkInPlaceRenewal(t *testing.T, path string, r *resolvConf, told <-chan []netip.Addr) {
	t.Helper()
	takenBackWith(t, path, renewedInPlace)
	toldOnly(t, told, renewedInPlaceServers)
	if p := r.Problem(); p != nil {
		t.Errorf("problem %v", p)
	}
	restoredTo(t, path, r, renewedInPlace)
}

// The tests that step a writer with seenSettling and settleSoon start
// with an hour's settle (steppedTiming): the writer runs in the test's
// process, so a stall of the process (a loaded machine, a SIGSTOP) stops
// the writer with the watch, and a shorter settle would end in the stall
// and take a file the writer hadn't finished, as the product should for
// a writer that went quiet that long. The cap is past the settle: a
// settle the cap cuts short is measured from its start, not from the
// last change.

// pollOnly gives the watch no change events, as on a bind mount, whose
// events go to the source file's directory, or where there are none: a
// change only the poll sees must keep the settle going on its own.
func pollOnly(t *testing.T) {
	t.Helper()
	watch := watchResolvConf
	t.Cleanup(func() { watchResolvConf = watch })
	watchResolvConf = func(string) (func(int) <-chan bool, func()) {
		return func(int) <-chan bool { return nil }, func() {}
	}
}

// steppedTiming is the timing of a test that steps its writer, the watch
// polling every check.
func steppedTiming(check time.Duration) resolvConfTiming {
	return resolvConfTiming{check: check, settle: time.Hour, settleMax: 2 * time.Hour}
}

// seenSettling waits until the watch has read the file at path as it is
// now, is settling it as another program's write still going on, and
// started its settle over at or after step, when the writer's last step
// began: a write still changing the file is never taken.
func seenSettling(t *testing.T, r *resolvConf, path string, step time.Time) {
	t.Helper()
	want := stateOf(readResolvConfFile(path))
	deadline := time.Now().Add(5 * time.Second)
	for {
		r.mu.Lock()
		seen := r.foreign != nil && r.foreign.last == want
		restarted := seen && !r.foreign.quietUntil.Before(step.Add(r.timing.settle))
		r.mu.Unlock()
		if restarted {
			return
		}
		if time.Now().After(deadline) {
			if seen {
				t.Fatalf("the watch read the file as it is now, but did not start its settle over:\n%q", want.content)
			}
			t.Fatalf("the watch is not settling the file as it is now:\n%q", want.content)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// settleSoon shortens the settle, once the writer is done, and wakes the
// watch to time it again. After seenSettling: the watch has started,
// and with it its unlocked read of its timing.
func settleSoon(t *testing.T, r *resolvConf) {
	t.Helper()
	r.mu.Lock()
	r.timing.settle = 100 * time.Millisecond
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	case <-time.After(5 * time.Second):
		t.Fatal("the watch never took the wake")
	}
}

// writeInPlaceStepped truncates path, then appends renewedInPlace a line
// at a time, each step seen settling before the next.
func writeInPlaceStepped(t *testing.T, r *resolvConf, path string) {
	t.Helper()
	step := time.Now()
	truncateFile(t, path)
	seenSettling(t, r, path, step)
	for _, line := range renewedInPlaceLines {
		step = time.Now()
		appendFile(t, path, line)
		seenSettling(t, r, path, step)
	}
}

// Woken by change events only (the poll is out of the way): the close
// after the truncation wakes the watch, each append's close starts the
// settle over, and the appends are not lost to the managed file.
func TestResolvConfAnInPlaceWriterSettlesBeforeItIsRead(t *testing.T) {
	hasChangeEvents(t)
	path, r, told := startInPlace(t, steppedTiming(time.Hour))
	writeInPlaceStepped(t, r, path)
	settleSoon(t, r)
	checkInPlaceRenewal(t, path, r, told)
}

// The poll reads the file empty between the truncation and the appends,
// and then each part as it grows: with no change events, a changed file
// is the only sign the write goes on (a bind mount). Each part is read
// before the next is written, starts the settle over, and none is taken.
func TestResolvConfAPollThatReadsAnInPlaceWriteEmptyWaits(t *testing.T) {
	pollOnly(t)
	path, r, told := startInPlace(t, steppedTiming(20*time.Millisecond))
	writeInPlaceStepped(t, r, path)
	settleSoon(t, r)
	checkInPlaceRenewal(t, path, r, told)
}

// A writer that keeps rewriting the same content keeps the settle going:
// each rewrite is a change event that starts the settle over, though
// every read finds the same file.
func TestResolvConfARewriteOfTheSameContentKeepsTheSettleGoing(t *testing.T) {
	hasChangeEvents(t)
	path, r, told := startInPlace(t, steppedTiming(time.Hour))
	for range 5 {
		step := time.Now()
		overwriteInPlace(t, path, renewedInPlace)
		seenSettling(t, r, path, step)
	}
	settleSoon(t, r)
	checkInPlaceRenewal(t, path, r, told)
}

// A writer that never goes quiet (another program fighting over the
// file) is taken back at the settle's cap, not when it stops. The writer
// writes in place, so only the node's take-back, a rename, gives the
// file it opens another inode. (Reading the file for the managed one
// instead could miss it: the writer's next open truncates the node's
// file before it is read.)
//
// The bound is on when the take-back that wrote began writing, not on
// its rename: the new file's sync before it takes as long as the disk
// does, hundreds of milliseconds on a loaded one. A take-back that wrote
// nothing (the file written since its read) doesn't count. And it is on
// the time the test ran, not the time that passed: a stall of the whole
// process (a loaded machine) holds the watch's timers as well as the
// writer, and the take-back then begins at the end of the stall, past
// any bound in wall time. The writer measures the stalls as how late it
// opens the file after each sleep; only those before the take-back began
// are taken off.
func TestResolvConfAWriterThatNeverSettlesIsTakenBackAtTheCap(t *testing.T) {
	timing := resolvConfTiming{check: 20 * time.Millisecond, settle: 300 * time.Millisecond, settleMax: time.Second}
	const period = 100 * time.Millisecond
	path, r, _ := startInPlace(t, timing)
	var mu sync.Mutex
	var began time.Time // when the take-back that wrote began
	r.mu.Lock()
	rewrite := r.rewrite
	r.rewrite = func(path string, f resolvConfFile, content []byte, capped bool) error {
		at := time.Now()
		err := rewrite(path, f, content, capped)
		if err == nil && !bytes.Equal(content, f.content) {
			mu.Lock()
			if began.IsZero() {
				began = at
			}
			mu.Unlock()
		}
		return err
	}
	r.mu.Unlock()
	type stall struct {
		opened time.Time
		late   time.Duration
	}
	var stalls []stall
	start := time.Now()
	var prev fs.FileInfo
	due := start
	for i := 0; time.Since(start) < 3*time.Second; i++ {
		opened := time.Now()
		stalls = append(stalls, stall{opened, max(0, opened.Sub(due))})
		fi := overwriteInPlaceStat(t, path, fmt.Sprintf("nameserver 192.0.2.%d\n", 10+i%200))
		if prev != nil && !os.SameFile(prev, fi) {
			// The rename comes before the take-back returns and is
			// recorded.
			var b time.Time
			for deadline := time.Now().Add(5 * time.Second); b.IsZero(); time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the file was replaced, but by no take-back that wrote")
				}
				mu.Lock()
				b = began
				mu.Unlock()
			}
			var stalled time.Duration
			for _, s := range stalls {
				if s.opened.Before(b) {
					stalled += s.late
				}
			}
			if after := b.Sub(start) - stalled; after > timing.settleMax+timing.settle {
				t.Errorf("the take-back began after %v running (%v stalled), want within %v", after, stalled, timing.settleMax+timing.settle)
			}
			return
		}
		prev = fi
		due = time.Now().Add(period)
		time.Sleep(period)
	}
	t.Fatal("never taken back while the writer ran")
}

// overwriteInPlaceStat is overwriteInPlace through one open file, and
// that file's info.
func overwriteInPlaceStat(t *testing.T, path, s string) fs.FileInfo {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := f.Stat()
	if err == nil {
		_, err = f.WriteString(s)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// While another program's write keeps changing the file, each change
// starts the settle over, so it doesn't settle: the node says it isn't
// protected, and tells none of the files it reads meanwhile; once taken
// back, it is protected.
func TestResolvConfProblemReportsAWriteThatDoesNotSettle(t *testing.T) {
	path, r, told := startInPlace(t, steppedTiming(20*time.Millisecond))
	for i := range 5 {
		step := time.Now()
		overwriteInPlace(t, path, fmt.Sprintf("nameserver 192.0.2.%d\n", 10+i))
		seenSettling(t, r, path, step)
		if p := r.Problem(); !slices.Equal(Causes(p), []string{"another program's " + path + " is taken back once its write settles"}) {
			t.Errorf("problem %v while the write goes on (file %d), want unprotected by another program's file", p, i+1)
		}
	}
	step := time.Now()
	overwriteInPlace(t, path, renewedInPlace)
	seenSettling(t, r, path, step)
	settleSoon(t, r)
	checkInPlaceRenewal(t, path, r, told)
}

// A file renamed into place is complete at its first sight: the rename's
// change event takes it at once, with no settle.
func TestResolvConfAFileRenamedInIsTakenAtOnce(t *testing.T) {
	hasChangeEvents(t)
	path, r, told := startInPlace(t, resolvConfTiming{check: time.Hour, settle: time.Hour, settleMax: time.Hour})
	writeFileAtomic(t, path, renewedInPlace)
	checkInPlaceRenewal(t, path, r, told)
}

// withWatchHook runs setUp with the file at path when the watch of a
// resolv.conf is set up, and started when it is started, each before the
// real step. Either may be nil.
func withWatchHook(t *testing.T, setUp, started func(path string)) {
	t.Helper()
	watch := watchResolvConf
	t.Cleanup(func() { watchResolvConf = watch })
	watchResolvConf = func(path string) (func(int) <-chan bool, func()) {
		if setUp != nil {
			setUp(path)
		}
		start, closeWatch := watch(path)
		return func(own int) <-chan bool {
			if started != nil {
				started(path)
			}
			return start(own)
		}, closeWatch
	}
}

// The watch is set up before the take-over writes the file, and so before
// it returns: another program's file renamed in right after the
// take-over (reacting to the new TUN) is seen at once, not at the poll.
func TestResolvConfIsWatchedBeforeTheTakeOverWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, []byte(isp), 0o644); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var atSetUp []byte
	setUp, started := false, false
	withWatchHook(t, func(path string) {
		b, _ := os.ReadFile(path)
		mu.Lock()
		defer mu.Unlock()
		atSetUp, setUp = b, true
	}, func(string) {
		mu.Lock()
		defer mu.Unlock()
		started = true
	})
	r, err := setResolvConfTimed(path, "", testSystem, resolvConfTiming{check: time.Hour, settle: time.Hour, settleMax: time.Hour})
	mu.Lock()
	gotSetUp, gotStarted, gotAtSetUp := setUp, started, string(atSetUp)
	mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Restore() })
	if !gotSetUp || !gotStarted {
		t.Fatalf("set up %t, started %t when the take-over returned", gotSetUp, gotStarted)
	}
	if gotAtSetUp != isp {
		t.Fatalf("watched only after the take-over wrote the file; it held:\n%s", gotAtSetUp)
	}
	if !managedWith(t, path, isp) {
		t.Fatalf("not taken over:\n%s", readString(t, path))
	}
}

// Another program's file renamed in after the take-over wrote the file,
// but before the watch started, is not lost to the poll: its event and
// the take-over's own are one signal, no rename, so it settles.
func TestResolvConfAFileRenamedInDuringTheTakeOverIsSeen(t *testing.T) {
	hasChangeEvents(t)
	withWatchHook(t, nil, func(path string) { writeFileAtomic(t, path, renewedInPlace) })
	path, r, told := startInPlace(t, resolvConfTiming{check: time.Hour, settle: 300 * time.Millisecond, settleMax: 10 * time.Second})
	checkInPlaceRenewal(t, path, r, told)
}

// Another program's file written before the take-over and only renamed
// in during it, right after the take-over's own rename: inotify merges
// the two IN_MOVED_TO events (the same watch, mask and name; the cookie
// isn't compared), so the queued events look like the take-over's own
// write alone. The file still settles, not waiting for the poll.
func TestResolvConfAFileRenamedInRightAfterTheTakeOverRenameIsSeen(t *testing.T) {
	hasChangeEvents(t)
	var tmp string
	withWatchHook(t, func(path string) {
		tmp = path + ".dhcp" // written before the watch: no event of its own
		if err := writeNew(tmp, []byte(renewedInPlace)); err != nil {
			t.Fatal(err)
		}
	}, func(path string) {
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
	})
	path, r, told := startInPlace(t, resolvConfTiming{check: time.Hour, settle: 300 * time.Millisecond, settleMax: 10 * time.Second})
	checkInPlaceRenewal(t, path, r, told)
}

// A take-over over the node's own file (left by a crash) writes nothing,
// so a file another program renames in during it is no write of the
// take-over's: the watch's start signals it, and it settles.
func TestResolvConfAFileRenamedInDuringATakeOverThatWritesNothingIsSeen(t *testing.T) {
	hasChangeEvents(t)
	atStart, _ := countSignals(t, func(path string) { writeFileAtomic(t, path, renewedInPlace) })
	own := string(render(testSystem, []byte(isp), ""))
	path, r, told := startInPlaceFrom(t, own, resolvConfTiming{check: time.Hour, settle: 300 * time.Millisecond, settleMax: 10 * time.Second})
	if atStart() != 1 {
		t.Error("the watch's start signalled nothing: the file renamed in was taken for the take-over's own write")
	}
	checkInPlaceRenewal(t, path, r, told)
}

// An apply that writes nothing (an Update with the same configuration)
// keeps the file it read as the node's own: another program's file
// renamed in between its read and its end is still renamed in, and is
// taken at once.
func TestResolvConfAFileRenamedInDuringAnApplyThatWritesNothingIsTakenAtOnce(t *testing.T) {
	hasChangeEvents(t)
	path, r, told := startInPlace(t, resolvConfTiming{check: time.Hour, settle: time.Hour, settleMax: time.Hour})
	r.mu.Lock()
	c, rewrite, once := r.cfg, r.rewrite, false
	r.rewrite = func(path string, f resolvConfFile, content []byte, capped bool) error {
		err := rewrite(path, f, content, capped)
		if err == nil && bytes.Equal(content, f.content) && !once { // wrote nothing
			once = true
			if err := replace(path, func(tmp string) error { return writeNew(tmp, []byte(renewedInPlace)) }, nil); err != nil {
				t.Error(err)
			}
		}
		return err
	}
	r.mu.Unlock()
	if err := r.Update(c); err != nil {
		t.Fatal(err)
	}
	checkInPlaceRenewal(t, path, r, told)
}

// A file another program creates at the path after the take-over wrote
// it, before the watch started, settles: the take-over's own rename
// doesn't make the empty file a renamed-in one.
func TestResolvConfAFileCreatedDuringTheTakeOverSettles(t *testing.T) {
	hasChangeEvents(t)
	var f *os.File
	withWatchHook(t, nil, func(path string) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		var err error
		if f, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); err != nil {
			t.Fatal(err)
		}
	})
	step := time.Now()
	path, r, told := startInPlace(t, steppedTiming(time.Hour))
	seenSettling(t, r, path, step) // the creation is seen, empty
	step = time.Now()
	_, err := f.WriteString(renewedInPlace)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	seenSettling(t, r, path, step)
	settleSoon(t, r)
	checkInPlaceRenewal(t, path, r, told)
}

// The take-over's own write, the watch being set up before it, raises
// no signal: the watch doesn't read it as another program's write, and a
// file renamed in right after the take-over, before the watch's first
// read, is taken at once (a pending signal for the take-over's own write
// would make it settle). The watch is held, not yet reading, in the
// first tell of the upstreams until the file is renamed in.
func TestResolvConfAFileRenamedInRightAfterTheTakeOverIsTakenAtOnce(t *testing.T) {
	hasChangeEvents(t)
	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, []byte(isp), 0o644); err != nil {
		t.Fatal(err)
	}
	held, renamedIn := make(chan struct{}, 1), make(chan struct{})
	told := make(chan []netip.Addr, 64)
	c := testSystem
	c.Upstreams, c.UpstreamsUnknown = func(a []netip.Addr) {
		select {
		case held <- struct{}{}:
		default:
		}
		<-renamedIn
		told <- a
	}, true
	r, err := setResolvConfTimed(path, "", c, resolvConfTiming{check: time.Hour, settle: time.Hour, settleMax: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Restore() })
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("the watch never told the take-over's upstreams")
	}
	writeFileAtomic(t, path, renewedInPlace)
	close(renamedIn)
	takenBackWith(t, path, renewedInPlace)
	toldAtLast(t, told, renewedInPlaceServers)
	if p := r.Problem(); p != nil {
		t.Errorf("problem %v", p)
	}
}

// countSignals counts the change signals the watch of a resolv.conf
// sends from its start on, passing them on; started, if set, runs with
// the file's path before the real start. total is the count so far, and
// atStart is how many the start itself sent: one for the changes queued
// during the take-over, or none.
func countSignals(t *testing.T, started func(path string)) (atStart, total func() int) {
	t.Helper()
	var mu sync.Mutex
	first, signals := 0, 0
	ctx := t.Context()
	watch := watchResolvConf
	t.Cleanup(func() { watchResolvConf = watch })
	watchResolvConf = func(path string) (func(int) <-chan bool, func()) {
		start, closeWatch := watch(path)
		return func(own int) <-chan bool {
			if started != nil {
				started(path)
			}
			ch := start(own)
			mine := make(chan bool, 1)
			select {
			case renamed := <-ch:
				mu.Lock()
				first, signals = 1, 1
				mu.Unlock()
				mine <- renamed
			default:
			}
			go func() {
				for {
					select {
					case renamed := <-ch:
						mu.Lock()
						signals++
						mu.Unlock()
						mine <- renamed
					case <-ctx.Done():
						return
					}
				}
			}()
			return mine
		}, closeWatch
	}
	return func() int { mu.Lock(); defer mu.Unlock(); return first },
		func() int { mu.Lock(); defer mu.Unlock(); return signals }
}

// The take-over's own write leaves the watch nothing to do: no change
// signal, no rewrite, no problem.
func TestResolvConfTheTakeOverOwnWriteIsNoChange(t *testing.T) {
	hasChangeEvents(t)
	_, signals := countSignals(t, nil)
	path, r, _ := startInPlace(t, resolvConfTiming{check: time.Hour, settle: time.Hour, settleMax: time.Hour})
	written, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if n := signals(); n != 0 {
		t.Errorf("%d change signals after the take-over, want none: its own write is no change", n)
	}
	if fi, err := os.Lstat(path); err != nil || !os.SameFile(fi, written) || !fi.ModTime().Equal(written.ModTime()) {
		t.Errorf("the file was written again after the take-over (err %v)", err)
	}
	if p := r.Problem(); p != nil {
		t.Errorf("problem %v", p)
	}
	if !managedWith(t, path, isp) {
		t.Errorf("not the take-over's file:\n%s", readString(t, path))
	}
}

// A file created at the path is another file than the node's before its
// first byte is written (rm then `cat >`, an editor writing a new file,
// install): the change event of its creation and the poll find it new
// and empty, and it settles like a write in place. The removal raises no
// watched event, so with change events only nothing happens until the
// creation; removed a while first, the new file is less likely to get
// the removed one's inode number, which would make it look like the
// node's file and settle whatever the rule for a new file.
func TestResolvConfAFileCreatedAtThePathSettles(t *testing.T) {
	for _, tc := range []struct {
		name    string
		events  bool
		removed time.Duration // how long there is no file
	}{
		{"change events", true, 0},
		{"change events, removed a while", true, 150 * time.Millisecond},
		{"poll", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := 20 * time.Millisecond
			if tc.events {
				hasChangeEvents(t)
				check = time.Hour
			} else {
				pollOnly(t)
			}
			path, r, told := startInPlace(t, steppedTiming(check))
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			time.Sleep(tc.removed)
			step := time.Now()
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			seenSettling(t, r, path, step) // the creation is seen, empty
			step = time.Now()
			_, err = f.WriteString(renewedInPlace)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				t.Fatal(err)
			}
			seenSettling(t, r, path, step)
			settleSoon(t, r)
			checkInPlaceRenewal(t, path, r, told)
		})
	}
}

// Problem follows one rule, with no model of the writer: unprotected
// while another program's file is in place and for the hold after each
// take-back. So a writer faster than the settle (taken back at the cap),
// one whose every write settles, and one that writes every few seconds
// are all reported for as long as they write, and Problem clears within
// the hold once they stop. The product's timings, polled often.
func TestResolvConfAWriterFightingOverTheFileIsUnprotectedAtAnyPeriod(t *testing.T) {
	timing := resolvConfTimes
	timing.check = 20 * time.Millisecond
	for _, period := range []time.Duration{100 * time.Millisecond, 600 * time.Millisecond, 3 * time.Second} {
		t.Run(period.String(), func(t *testing.T) {
			t.Parallel()
			path, r, _ := startInPlace(t, timing)
			start := time.Now()
			next := start
			for now := start; now.Sub(start) < 3200*time.Millisecond; now = time.Now() {
				if !now.Before(next) {
					overwriteInPlace(t, path, renewedInPlace)
					next = next.Add(period)
				}
				// The watch sees the first write within a poll.
				if now.Sub(start) > 300*time.Millisecond {
					if p := r.Problem(); !Unprotected(p) {
						t.Fatalf("problem %v at %v while the writer goes on, want unprotected", p, now.Sub(start).Round(time.Millisecond))
					}
				}
				time.Sleep(10 * time.Millisecond)
			}
			takenBackWith(t, path, renewedInPlace)
			deadline := time.Now().Add(timing.hold + time.Second)
			for p := r.Problem(); p != nil; p = r.Problem() {
				if time.Now().After(deadline) {
					t.Fatalf("problem %v a hold after the writer stopped", p)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

// An Update the watch hasn't seen a write before (no poll, and an open
// with O_TRUNC makes no change event before its close) reads the file
// itself, and leaves a write in progress to the watch: the configuration
// is the new one, the original the writer's whole file.
func TestResolvConfAnUpdateDuringAnUnseenWriteWaitsForIt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		finish func(t *testing.T, path string, update func())
	}{
		{"appends", func(t *testing.T, path string, update func()) {
			truncateFile(t, path)
			update()
			appendFile(t, path, renewedInPlace)
		}},
		{"one open", func(t *testing.T, path string, update func()) {
			writeThroughOneOpen(t, path, update)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, r, told := startInPlace(t, resolvConfTiming{check: time.Hour, settle: 300 * time.Millisecond, settleMax: 10 * time.Second})
			tc.finish(t, path, func() { updateSearch(t, r, told) })
			checkUpdatedRenewal(t, path, r, told)
		})
	}
}

// An Update while the watch settles a write leaves the rewrite to it.
func TestResolvConfAnUpdateWhileAWriteSettlesWaitsForIt(t *testing.T) {
	path, r, told := startInPlace(t, resolvConfTiming{check: 20 * time.Millisecond, settle: 2 * time.Second, settleMax: 10 * time.Second})
	writeThroughOneOpen(t, path, func() {
		time.Sleep(100 * time.Millisecond) // polls read the file empty: a settle begins
		updateSearch(t, r, told)
		if !Deferred(r) {
			t.Error("an Update during a settle is not reported deferred")
		}
	})
	checkUpdatedRenewal(t, path, r, told)
	if Deferred(r) {
		t.Error("still deferred after the settle")
	}
}

// writeThroughOneOpen writes renewedInPlace the way `cat > file` does,
// one open with O_TRUNC, running during between the truncation and the
// write.
func writeThroughOneOpen(t *testing.T, path string, during func()) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	during()
	_, err = f.WriteString(renewedInPlace)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
}

// updateSearch updates r to search other.internal.
func updateSearch(t *testing.T, r *resolvConf, told chan []netip.Addr) {
	t.Helper()
	next := testSystem
	next.Search = []string{"other.internal"}
	next.Upstreams = func(a []netip.Addr) { told <- a }
	if err := r.Update(next); err != nil {
		t.Fatal(err)
	}
}

// checkUpdatedRenewal is checkInPlaceRenewal after updateSearch.
func checkUpdatedRenewal(t *testing.T, path string, r *resolvConf, told <-chan []netip.Addr) {
	t.Helper()
	takenBackWith(t, path, renewedInPlace)
	if got := readString(t, path); !strings.Contains(got, "\nsearch other.internal\n") {
		t.Errorf("the update is lost:\n%s", got)
	}
	checkInPlaceRenewal(t, path, r, told)
}

// A writer that pauses longer than the settle, and goes on past the cap,
// has its first part taken; what it appends then lands in the managed
// file and joins the original, so its servers are not lost.
//
// Each write is made under the configuration's lock, so none falls
// inside a take-back: a line written in place by a writer that opened
// the file before the take-back's last check and writes after its rename
// lands in the replaced file and is lost (RESIDUAL-RISKS.md RR5), and a
// stall (a loaded machine) can line the writer up with the take-back
// there. What the take-back does with a write before that check is
// TestResolvConfAWriteDuringATakeBackIsNotLost's.
func TestResolvConfASlowWriterPastTheCapKeepsItsServers(t *testing.T) {
	path, r, told := startInPlace(t, resolvConfTiming{check: 20 * time.Millisecond, settle: 100 * time.Millisecond, settleMax: 300 * time.Millisecond})
	underLock := func(write func()) {
		r.mu.Lock()
		defer r.mu.Unlock()
		write()
	}
	underLock(func() { truncateFile(t, path) })
	time.Sleep(400 * time.Millisecond)
	for _, line := range []string{"search lan\n", "nameserver 192.0.2.7\n", "nameserver 2001:db8::7\n"} {
		underLock(func() { appendFile(t, path, line) })
		time.Sleep(400 * time.Millisecond)
	}
	takenBackWith(t, path, renewedInPlace)
	toldAtLast(t, told, renewedInPlaceServers)
	restoredTo(t, path, r, renewedInPlace)
}

// writingBefore is rewrite running write once, before the first rewrite
// that writes something: another program writing the file between the
// read that rewrite was rendered from and its rename. write's error goes
// to errs.
func writingBefore(rewrite func(string, resolvConfFile, []byte, bool) error, write func(path string) error, errs chan<- error) func(string, resolvConfFile, []byte, bool) error {
	var once sync.Once
	return func(path string, f resolvConfFile, content []byte, capped bool) error {
		if !bytes.Equal(content, f.content) {
			once.Do(func() { errs <- write(path) })
		}
		return rewrite(path, f, content, capped)
	}
}

// appending appends s to the file at path, as `>> file` does.
func appending(s string) func(path string) error {
	return func(path string) error {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return err
		}
		_, err = f.WriteString(s)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	}
}

// wrote fails unless writingBefore's write ran, and without an error.
func wrote(t *testing.T, errs <-chan error) {
	t.Helper()
	select {
	case err := <-errs:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no rewrite wrote the file")
	}
}

// withNewRewrite makes the next resolvConf's rewrites writingBefore's.
func withNewRewrite(t *testing.T, write func(path string) error, errs chan<- error) {
	t.Helper()
	rewrite := newRewrite
	t.Cleanup(func() { newRewrite = rewrite })
	newRewrite = writingBefore(rewrite, write, errs)
}

// An in-place writer's next line, written after the take-back read the
// file and before its rename (while the take-back's new file is synced),
// is not renamed over: the take-back writes nothing and tells nothing of
// the file it read, and the file settles again and is taken whole. That
// is no failed take-back.
func TestResolvConfAWriteDuringATakeBackIsNotLost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, []byte(isp), 0o644); err != nil {
		t.Fatal(err)
	}
	var log lockedBuffer
	told := make(chan []netip.Addr, 64)
	c := testSystem
	c.Upstreams = func(a []netip.Addr) { told <- a }
	c.Log = slog.New(slog.NewTextHandler(&log, nil))
	r, err := setResolvConfTimed(path, "", c, resolvConfTiming{check: 20 * time.Millisecond, settle: 100 * time.Millisecond, settleMax: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Restore() })
	errs := make(chan error, 1)
	r.mu.Lock()
	r.rewrite = writingBefore(r.rewrite, appending("nameserver 2001:db8::7\n"), errs)
	r.mu.Unlock()
	overwriteInPlace(t, path, "nameserver 192.0.2.7\n")
	wrote(t, errs)
	want := "nameserver 192.0.2.7\nnameserver 2001:db8::7\n"
	takenBackWith(t, path, want)
	toldOnly(t, told, renewedInPlaceServers)
	if p := r.Problem(); p != nil {
		t.Errorf("problem %v", p)
	}
	restoredTo(t, path, r, want)
	if strings.Contains(log.String(), "failed") {
		t.Errorf("reported as a failed take-back:\n%s", log.String())
	}
}

// The path is checked after the new file is made and synced, right before
// the rename: a line appended while the new file is written and synced
// (the window a loaded disk makes long) is not renamed over.
func TestResolvConfARewriteChecksThePathAfterItsNewFileIsSynced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, []byte(isp), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := readResolvConfFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const line = "nameserver 192.0.2.9\n"
	err = replace(path, func(tmp string) error {
		if err := writeNew(tmp, []byte("nameserver 192.0.2.1\n")); err != nil {
			return err
		}
		return appending(line)(path)
	}, func() error { return stillAt(path, f) })
	if !errors.Is(err, errChangedSinceRead) {
		t.Errorf("replace returned %v, want %v", err, errChangedSinceRead)
	}
	if got := readString(t, path); got != isp+line {
		t.Errorf("the line appended while the new file was synced is lost:\n%s", got)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(path), ".resolv.conf.thinkpol")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the new file is left behind: %v", err)
	}
}

// A writer that writes the file again within every take-back (while the
// take-back's new file is synced, slower than the writer on a loaded
// disk) is still taken back at the settle's cap: past it, the take-back
// writes over whatever is there.
func TestResolvConfATakeBackAtTheCapWritesOverAWriteSinceItsRead(t *testing.T) {
	path, r, _ := startInPlace(t, resolvConfTiming{check: 20 * time.Millisecond, settle: 50 * time.Millisecond, settleMax: 300 * time.Millisecond})
	var writes atomic.Int32
	r.mu.Lock()
	rewrite := r.rewrite
	r.rewrite = func(path string, f resolvConfFile, content []byte, capped bool) error {
		if !bytes.Equal(content, f.content) {
			n := writes.Add(1)
			if err := os.WriteFile(path, []byte(fmt.Sprintf("nameserver 192.0.2.%d\n", 10+n%200)), 0o644); err != nil {
				return err
			}
		}
		return rewrite(path, f, content, capped)
	}
	r.mu.Unlock()
	overwriteInPlace(t, path, "nameserver 192.0.2.10\n")
	deadline := time.Now().Add(5 * time.Second)
	for !parseResolvConf([]byte(readString(t, path))).managed {
		if time.Now().After(deadline) {
			t.Fatalf("never taken back; %d take-backs each found the file written since their read", writes.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The same with a writer that renames a new file in within every
// take-back: each one is a whole write, taken at once, whose take-back
// finds a newer rename. Past the settle's cap the take-back writes over
// it all the same. No poll: a poll's pass that reads before the rename's
// event comes judges the file in place, which a pass on that event
// doesn't.
func TestResolvConfATakeBackAtTheCapWritesOverAFileRenamedInSinceItsRead(t *testing.T) {
	hasChangeEvents(t)
	path, r, _ := startInPlace(t, resolvConfTiming{check: time.Hour, settle: 50 * time.Millisecond, settleMax: 300 * time.Millisecond})
	var writes atomic.Int32
	r.mu.Lock()
	rewrite := r.rewrite
	r.rewrite = func(path string, f resolvConfFile, content []byte, capped bool) error {
		if !bytes.Equal(content, f.content) {
			n := writes.Add(1)
			tmp := filepath.Join(filepath.Dir(path), "resolv.conf.new")
			if err := os.WriteFile(tmp, []byte(fmt.Sprintf("nameserver 192.0.2.%d\n", 10+n%200)), 0o644); err != nil {
				return err
			}
			if err := os.Rename(tmp, path); err != nil {
				return err
			}
			time.Sleep(10 * time.Millisecond) // the take-back's new file synced meanwhile
		}
		return rewrite(path, f, content, capped)
	}
	r.mu.Unlock()
	overwriteInPlace(t, path, "nameserver 192.0.2.10\n")
	deadline := time.Now().Add(5 * time.Second)
	for !parseResolvConf([]byte(readString(t, path))).managed {
		if time.Now().After(deadline) {
			t.Fatalf("never taken back; %d take-backs each found a file renamed in since their read", writes.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// An Update whose rewrite finds the file changed since its read (a line
// appended by hand meanwhile) writes nothing over it: it leaves the
// configuration to the watch, which takes the file back once it settles,
// the line in the original and the update in effect.
func TestResolvConfAnUpdateOverAWriteSinceItsReadWaitsForIt(t *testing.T) {
	path, r, told := startInPlace(t, resolvConfTiming{check: 20 * time.Millisecond, settle: 100 * time.Millisecond, settleMax: 10 * time.Second})
	errs := make(chan error, 1)
	r.mu.Lock()
	r.rewrite = writingBefore(r.rewrite, appending("nameserver 192.0.2.9\n"), errs)
	r.mu.Unlock()
	updateSearch(t, r, told)
	wrote(t, errs)
	want := isp + "nameserver 192.0.2.9\n"
	takenBackWith(t, path, want)
	if got := readString(t, path); !strings.Contains(got, "\nsearch other.internal\n") {
		t.Errorf("the update is lost:\n%s", got)
	}
	toldOnly(t, told, []netip.Addr{netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("2001:db8::53"), netip.MustParseAddr("192.0.2.9")})
	if p := r.Problem(); p != nil {
		t.Errorf("problem %v", p)
	}
	restoredTo(t, path, r, want)
}

// Another program's write between the take-over's read and its rename
// is not renamed over: the take-over writes nothing, tells nothing of the
// file it read, and the watch takes the file back once it settles, the
// write in the original. That file is told whether the caller had read
// the OS's resolvers before (the take-over's read is what it is told
// against) or not (its first good read).
func TestResolvConfAWriteDuringTheTakeOverIsNotLost(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(fmt.Sprintf("UpstreamsUnknown=%t", unknown), func(t *testing.T) {
			errs := make(chan error, 1)
			withNewRewrite(t, appending("nameserver 192.0.2.9\n"), errs)
			path := filepath.Join(t.TempDir(), "resolv.conf")
			if err := os.WriteFile(path, []byte(isp), 0o644); err != nil {
				t.Fatal(err)
			}
			told := make(chan []netip.Addr, 64)
			c := testSystem
			c.Upstreams = func(a []netip.Addr) { told <- a }
			c.UpstreamsUnknown = unknown
			// No settle ends before the checks below: a stall of the test
			// right after the take-over can't let the watch take the file
			// back first.
			r, err := setResolvConfTimed(path, "", c, resolvConfTiming{check: 20 * time.Millisecond, settle: time.Hour, settleMax: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = r.Restore() })
			// What the agent asks right after the take-over: the file
			// isn't the node's yet.
			if !Deferred(r) {
				t.Error("not deferred right after a take-over that wrote nothing")
			}
			if p := r.Problem(); !Unprotected(p) {
				t.Errorf("problem %v right after a take-over that wrote nothing, want unprotected", p)
			}
			// Then the settle is shortened and the watch woken to time it
			// again. The watch reads its timing unlocked as it starts: the
			// second send completes only once it took the first, after
			// that read.
			r.wake <- struct{}{}
			r.wake <- struct{}{}
			r.mu.Lock()
			r.timing.settle, r.timing.settleMax = 100*time.Millisecond, 10*time.Second
			r.mu.Unlock()
			r.wake <- struct{}{}
			wrote(t, errs)
			want := isp + "nameserver 192.0.2.9\n"
			takenBackWith(t, path, want)
			toldOnly(t, told, []netip.Addr{netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("2001:db8::53"), netip.MustParseAddr("192.0.2.9")})
			if p := r.Problem(); p != nil {
				t.Errorf("problem %v", p)
			}
			restoredTo(t, path, r, want)
		})
	}
}

// A file created at a missing path during the take-over, still empty (a
// writer's `> file` before its first line), is not renamed over, and
// with nothing written yet it is no write of the node's own: it settles
// like any other write, not taken at once.
func TestResolvConfAFileCreatedDuringTheTakeOverOfNoFileSettles(t *testing.T) {
	errs := make(chan error, 1)
	withNewRewrite(t, func(path string) error { return os.WriteFile(path, nil, 0o644) }, errs)
	path := filepath.Join(t.TempDir(), "resolv.conf")
	r, err := setResolvConfTimed(path, "", testSystem, resolvConfTiming{check: 20 * time.Millisecond, settle: time.Hour, settleMax: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Restore() })
	wrote(t, errs)
	// Through several of the watch's polls: it is woken at its start.
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if got := readString(t, path); got != "" {
			t.Fatalf("taken at once:\n%s", got)
		}
		if !r.deferred() {
			t.Fatal("the file created during the take-over is not being settled")
		}
	}
}

// A line appended to the managed file by hand joins the original: it is
// told, and Restore puts it back.
func TestResolvConfAHandAppendSurvivesRestore(t *testing.T) {
	path, r, told := startInPlace(t, resolvConfTiming{check: 20 * time.Millisecond, settle: 100 * time.Millisecond, settleMax: time.Second})
	appendFile(t, path, "nameserver 192.0.2.9\n")
	want := isp + "nameserver 192.0.2.9\n"
	takenBackWith(t, path, want)
	toldOnly(t, told, []netip.Addr{netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("2001:db8::53"), netip.MustParseAddr("192.0.2.9")})
	restoredTo(t, path, r, want)
}

// An Update left to the watch whose write then fails is not lost: the
// watch logs it, and Problem reports it.
func TestResolvConfADeferredUpdateThatFailsShowsInProblem(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, []byte(isp), 0o644); err != nil {
		t.Fatal(err)
	}
	var log lockedBuffer
	told := make(chan []netip.Addr, 8)
	c := testSystem
	c.Upstreams = func(a []netip.Addr) { told <- a }
	c.Log = slog.New(slog.NewTextHandler(&log, nil))
	r, err := setResolvConfTimed(path, "", c, resolvConfTiming{check: 20 * time.Millisecond, settle: 100 * time.Millisecond, settleMax: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Restore() })
	dir := filepath.Dir(path)
	// The rewrite's temporary file can't be created: the rename fails.
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	writeThroughOneOpen(t, path, func() {
		next := c
		next.Search = []string{"other.internal"}
		if err := r.Update(next); err != nil {
			t.Fatal(err)
		}
	})
	// The failure is logged after the lock is released: wait for both.
	deadline := time.Now().Add(5 * time.Second)
	for {
		p := r.Problem()
		logged := strings.Contains(log.String(), "taking back resolv.conf failed")
		if slices.Contains(Causes(p), "rewriting "+path+" failed") && logged {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the failed rewrite: problem %v, logged %t:\n%s", p, logged, log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A rewrite that fails partway (a bind mount's write in place: the file
// truncated, then part of the new content) leaves a file that starts
// with what the node wrote before: the rest is the node's own lines, not
// another program's appended ones, and never joins the original.
func TestResolvConfAPartialRewriteIsNotTakenAsAppendedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf") // no file: the original is empty
	c := testSystem
	c.Search = nil
	r, err := setResolvConfTimed(path, "", c, resolvConfTiming{check: 20 * time.Millisecond, settle: 50 * time.Millisecond, settleMax: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Restore() })
	r.mu.Lock()
	failed := false
	r.rewrite = func(path string, f resolvConfFile, content []byte, capped bool) error {
		if failed {
			return rewriteResolvConf(path, f, content, capped)
		}
		failed = true
		// The node's servers, then the write fails before the search line.
		end := bytes.Index(content, []byte("search "))
		if err := os.WriteFile(path, content[:end], 0o644); err != nil {
			return err
		}
		return partialWriteError{errors.New("injected: write failed partway")}
	}
	r.mu.Unlock()
	next := c
	next.Servers = append(slices.Clone(c.Servers), netip.MustParseAddr("100.64.0.3"))
	next.Search = []string{"home.internal"}
	if err := r.Update(next); err == nil {
		t.Fatal("the injected failure is lost")
	}
	deadline := time.Now().Add(5 * time.Second)
	for r.Problem() != nil {
		if time.Now().After(deadline) {
			t.Fatalf("not rewritten after the failure: problem %v", r.Problem())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if m := parseResolvConf([]byte(readString(t, path))); len(m.original) != 0 {
		t.Errorf("the node's own lines joined the original: %q", m.original)
	}
	restoredTo(t, path, r, "")
}

// A rewrite whose new file failed before its rename (no space for it,
// no permission) left the path as it was: a line appended by hand before
// the next rewrite is the hand's, and joins the original.
func TestResolvConfARewriteThatFailedBeforeItsRenameKeepsAHandAppend(t *testing.T) {
	path, r, told := startInPlace(t, resolvConfTiming{check: 20 * time.Millisecond, settle: 100 * time.Millisecond, settleMax: time.Second})
	r.mu.Lock()
	failed := false
	r.rewrite = func(path string, f resolvConfFile, content []byte, capped bool) error {
		if failed {
			return rewriteResolvConf(path, f, content, capped)
		}
		failed = true
		appendFile(t, path, "nameserver 192.0.2.9\n")
		return errors.New("injected: no space for the new file")
	}
	r.mu.Unlock()
	next := testSystem
	next.Search = []string{"other.internal"}
	next.Upstreams = func(a []netip.Addr) { told <- a }
	if err := r.Update(next); err == nil {
		t.Fatal("the injected failure is lost")
	}
	want := isp + "nameserver 192.0.2.9\n"
	takenBackWith(t, path, want)
	restoredTo(t, path, r, want)
}

// A rewrite in place that failed partway can end inside the original's
// lines: the original kept in memory is taken, not what is left of it.
func TestResolvConfARewriteThatFailedPartwayKeepsTheWholeOriginal(t *testing.T) {
	path, r, _ := startInPlace(t, resolvConfTiming{check: 20 * time.Millisecond, settle: 100 * time.Millisecond, settleMax: time.Second})
	r.mu.Lock()
	failed := false
	r.rewrite = func(path string, f resolvConfFile, content []byte, capped bool) error {
		if failed {
			return rewriteResolvConf(path, f, content, capped)
		}
		failed = true
		// Cut inside the original's last line, its options.
		if err := os.WriteFile(path, content[:len(content)-len("attempts:2\n")], 0o644); err != nil {
			return err
		}
		return partialWriteError{errors.New("injected: write failed partway")}
	}
	r.mu.Unlock()
	next := testSystem
	next.Search = []string{"other.internal"}
	if err := r.Update(next); err == nil {
		t.Fatal("the injected failure is lost")
	}
	takenBackWith(t, path, isp)
	restoredTo(t, path, r, isp)
}

// A change signal that came while the watch read the file joins the
// event that woke it: a rename stays a rename only if the pending change
// is one too; a wake with no change event (a poll, the quiet timer)
// takes the pending change as it is; Update's wake is never a rename.
func TestResolvConfWatchTakesInAChangeThatCameDuringTheRead(t *testing.T) {
	renamed := event{changed: true, renamed: true}
	for _, tc := range []struct {
		name    string
		ev      event
		pending []bool
		want    event
	}{
		{"rename, nothing pending", renamed, nil, renamed},
		{"rename, a rename pending", renamed, []bool{true}, renamed},
		{"rename, a write pending", renamed, []bool{false}, event{changed: true}},
		{"Update's wake, a rename pending", event{changed: true}, []bool{true}, event{changed: true}},
		{"poll, a rename pending", event{}, []bool{true}, renamed},
		{"quiet ended, a write pending", event{quietEnded: true}, []bool{false}, event{changed: true, quietEnded: true}},
		{"poll, nothing pending", event{}, nil, event{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := make(chan bool, 1)
			for _, p := range tc.pending {
				ch <- p
			}
			got, took := withPending(tc.ev, ch)
			if got != tc.want || took != (len(tc.pending) > 0) {
				t.Errorf("got %+v, took %t; want %+v, took %t", got, took, tc.want, len(tc.pending) > 0)
			}
		})
	}
	if got, took := withPending(renamed, nil); got != renamed || took {
		t.Errorf("with no change events: got %+v, took %t; want %+v", got, took, renamed)
	}
}

// A change signal taken in after a read makes the watch read the file
// again: another program's file renamed in after a read of the node's own
// is judged by a read that sees it, not taken for the node's own.
func TestResolvConfWatchReadsAgainAfterTakingInAChange(t *testing.T) {
	own := resolvConfFile{content: []byte("own"), read: true}
	theirs := resolvConfFile{content: []byte("theirs"), read: true}
	ch := make(chan bool, 1)
	reads := 0
	read := func() (resolvConfFile, error) {
		reads++
		if reads == 1 {
			ch <- true // renamed in right after this read
			return own, nil
		}
		return theirs, nil
	}
	ev, f, err := readJudged(read, event{}, ch)
	if err != nil || string(f.content) != "theirs" || ev != (event{changed: true, renamed: true}) {
		t.Errorf("judged %q with %+v (err %v), want the file renamed in with a rename", f.content, ev, err)
	}
	// Signals that keep coming end the reads at the bound; the last one
	// stays pending, for the next wake.
	reads = 0
	endless := func() (resolvConfFile, error) {
		reads++
		ch <- false
		return own, nil
	}
	if _, _, err := readJudged(endless, event{}, ch); err != nil {
		t.Fatal(err)
	}
	if reads != maxRereads+1 || len(ch) != 1 {
		t.Errorf("%d reads, %d signals pending; want %d and 1", reads, len(ch), maxRereads+1)
	}
}

// failPartway makes r's rewrites fail partway: each leaves the first cut
// bytes of what it would write, the way a write in place that runs out
// of space does, until the returned func lets them succeed. It counts the
// rewrites tried.
func failPartway(t *testing.T, r *resolvConf, cut func(content []byte) int) (succeed func(), tries func() int) {
	t.Helper()
	var mu sync.Mutex
	failing, n := true, 0
	r.mu.Lock()
	r.rewrite = func(path string, f resolvConfFile, content []byte, capped bool) error {
		mu.Lock()
		fail := failing
		n++
		mu.Unlock()
		if !fail {
			return rewriteResolvConf(path, f, content, capped)
		}
		if err := os.WriteFile(path, content[:cut(content)], 0o644); err != nil {
			return err
		}
		return partialWriteError{errors.New("injected: write failed partway")}
	}
	r.mu.Unlock()
	return func() { mu.Lock(); failing = false; mu.Unlock() },
		func() int { mu.Lock(); defer mu.Unlock(); return n }
}

// readUnderLock reads the file at path with r.mu held, as the watch
// does: a failing rewrite the poll retries truncates the file before it
// writes it, and a read in between finds it empty.
func readUnderLock(t *testing.T, r *resolvConf, path string) string {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	return readString(t, path)
}

// A rewrite in place that failed partway can leave the file empty or cut
// inside the header line, which no longer reads as managed: it is the
// node's own write all the same, retried with the original kept in
// memory, not another program's write to settle, take as the original
// and report (the hold is an hour here: a take-back would show).
func TestResolvConfARewriteCutBeforeItsHeaderEndsKeepsTheOriginal(t *testing.T) {
	for _, tc := range []struct {
		name string
		cut  func([]byte) int
	}{
		{"cut at 0 bytes", func([]byte) int { return 0 }},
		{"cut inside the header", func([]byte) int { return len(resolvConfHeader) / 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, r, _ := startInPlace(t, resolvConfTiming{check: 50 * time.Millisecond, settle: 100 * time.Millisecond, settleMax: time.Second, hold: time.Hour})
			succeed, _ := failPartway(t, r, tc.cut)
			next := testSystem
			next.Search = []string{"other.internal"}
			if err := r.Update(next); err == nil {
				t.Fatal("the injected failure is lost")
			}
			time.Sleep(150 * time.Millisecond) // retried, still failing
			if !errors.Is(r.Problem(), ErrUnprotected) {
				t.Errorf("a failing rewrite: problem %v", r.Problem())
			}
			succeed()
			deadline := time.Now().Add(5 * time.Second)
			for !managedWith(t, path, isp) || r.Problem() != nil {
				if time.Now().After(deadline) {
					t.Fatalf("not rewritten with the original after the failure: problem %v\n%s", r.Problem(), readString(t, path))
				}
				time.Sleep(20 * time.Millisecond)
			}
			restoredTo(t, path, r, isp)
		})
	}
}

// A rewrite in place that keeps failing partway inside the original's
// lines leaves the original cut short in the file: Restore puts back the
// whole one held in memory. Its own change events don't make it retry at
// once: a failing write retries on the poll.
func TestResolvConfRestoreAfterARewriteFailedPartwayPutsBackTheWholeOriginal(t *testing.T) {
	path, r, _ := startInPlace(t, resolvConfTiming{check: 100 * time.Millisecond, settle: 100 * time.Millisecond, settleMax: time.Second, hold: time.Hour})
	_, tries := failPartway(t, r, func(content []byte) int { return len(content) - len("attempts:2\n") })
	next := testSystem
	next.Search = []string{"other.internal"}
	if err := r.Update(next); err == nil {
		t.Fatal("the injected failure is lost")
	}
	time.Sleep(500 * time.Millisecond)
	if n := tries(); n > 10 {
		t.Errorf("%d rewrites tried in 500 ms with a 100 ms poll: retried on its own change events", n)
	}
	got := readUnderLock(t, r, path)
	if m := parseResolvConf([]byte(got)); !m.managed || string(m.original) == isp {
		t.Fatalf("the file is not cut inside the original:\n%s", got)
	}
	restoredTo(t, path, r, isp)
}

// Restore ends the management: an Update after it fails and leaves the
// restored file alone.
func TestResolvConfAnUpdateAfterRestoreFails(t *testing.T) {
	path, r, told := startInPlace(t, resolvConfTiming{check: 20 * time.Millisecond, settle: 100 * time.Millisecond, settleMax: time.Second})
	restoredTo(t, path, r, isp)
	next := testSystem
	next.Upstreams = func(a []netip.Addr) { told <- a }
	if err := r.Update(next); !errors.Is(err, errRestored) {
		t.Errorf("Update after Restore: %v, want %v", err, errRestored)
	}
	if got := readString(t, path); got != isp {
		t.Errorf("Update after Restore wrote\n%s", got)
	}
}

// An empty /etc/resolv.conf is a valid configuration (the resolver then
// asks the local host): one that stays empty past the settle is the new
// original, naming no server, and Restore puts it back empty.
func TestResolvConfAnEmptyFileThatStaysIsTheOriginal(t *testing.T) {
	path, r, told := startInPlace(t, resolvConfTiming{check: 20 * time.Millisecond, settle: 100 * time.Millisecond, settleMax: time.Second})
	truncateFile(t, path)
	takenBackWith(t, path, "")
	toldNothing(t, told) // the previous upstreams are kept
	if p := r.Problem(); !errors.Is(p, ErrNoSystemUpstream) || Unprotected(p) {
		t.Errorf("problem %v, want no system upstream only", p)
	}
	restoredTo(t, path, r, "")
}

// While the first read is owed, a managed file whose original was a link
// reads the link's target; an empty target is no read, since the managed
// file would record it as no original and the retries would end. The
// target filled in later is told.
func TestResolvConfAnEmptyLinkTargetIsNotAGoodRead(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.conf")
	path := filepath.Join(dir, "resolv.conf")
	if err := os.Symlink("real.conf", path); err != nil { // dangling at setup
		t.Fatal(err)
	}
	told := make(chan []netip.Addr, 8)
	c := testSystem
	c.Upstreams, c.UpstreamsUnknown = func(a []netip.Addr) { told <- a }, true
	r, err := setResolvConfTimed(path, "", c, resolvConfTiming{check: time.Hour, settle: time.Hour, settleMax: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Restore() })
	if err := os.WriteFile(target, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	applyOnce(t, r)
	toldNothing(t, told)
	if p := r.Problem(); !errors.Is(p, ErrUpstreamsStale) {
		t.Errorf("problem after an empty target: %v", p)
	}
	writeFileAtomic(t, target, "nameserver 192.0.2.53\n")
	applyOnce(t, r)
	select {
	case got := <-told:
		if !slices.Equal(got, []netip.Addr{netip.MustParseAddr("192.0.2.53")}) {
			t.Errorf("told %v, want 192.0.2.53", got)
		}
	case <-time.After(time.Second):
		t.Fatal("never told the filled target")
	}
	if p := r.Problem(); p != nil {
		t.Errorf("problem after a good read: %v", p)
	}
}
