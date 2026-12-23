package dns

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
)

// The tests here write resolv.conf in place, the way busybox udhcpc's
// older script does (`echo -n > $RESOLV_CONF`, then one `echo … >>` per
// line), or through one open file, the way `cat >` does: the half-written
// file is what the watch must not take. They run in a fakeClock; what needs
// real change events is resolvconf_watch_linux_test.go's.

const renewedInPlace = "search lan\nnameserver 192.0.2.7\nnameserver 2001:db8::7\n"

var renewedInPlaceServers = []string{"192.0.2.7", "2001:db8::7"}

// polled finds writes by the poll, as on a bind mount, whose change events go
// to the source file's directory; notified by change events (withEvents) only.
var (
	polled   = resolvConfTiming{check: 20 * time.Millisecond, settle: 500 * time.Millisecond, settleMax: 10 * time.Second}
	notified = resolvConfTiming{check: time.Hour, settle: 500 * time.Millisecond, settleMax: 10 * time.Second}
)

// settled is long enough for a write found by either to settle.
var settled = polled.check + polled.settle

// withEvents makes the test the source of the next resolvConf's change
// events: it sends true for a file renamed in, false for any other write
// (watchFile's signals, TestWatchFileSignals).
func withEvents() chan bool {
	changes := make(chan bool, 1)
	watchResolvConf = func(string) (func(int) <-chan bool, func()) {
		return func(int) <-chan bool { return changes }, func() {}
	}
	return changes
}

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

// startInPlace manages a resolv.conf holding isp, telling its upstreams
// on told. It returns once the watch waits for a change.
func startInPlace(t *testing.T, timing resolvConfTiming) (string, *resolvConf, chan []netip.Addr) {
	t.Helper()
	path, r, told := startInPlaceFrom(t, isp, timing)
	synctest.Wait()
	return path, r, told
}

// startInPlaceFrom is startInPlace over a resolv.conf holding content, in a
// fakeClock or not.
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

// managedWith says the file at path is the managed one, with want as its
// original, pointing the OS at the node.
func managedWith(t *testing.T, path, want string) bool {
	t.Helper()
	got := readString(t, path)
	m := parseResolvConf([]byte(got))
	return m.managed && string(m.original) == want && slices.Equal(nameservers([]byte(got)), testSystem.Servers)
}

// takenBackWith says the managed file holds want as its original and points
// the OS at the node.
func takenBackWith(t *testing.T, path, want string) {
	t.Helper()
	if !managedWith(t, path, want) {
		t.Fatalf("not taken back with %q as the original:\n%s", want, readString(t, path))
	}
}

// toldLast says want was the last thing told.
func toldLast(t *testing.T, told <-chan []netip.Addr, want ...string) {
	t.Helper()
	var last []netip.Addr
	for len(told) > 0 {
		last = <-told
	}
	if !slices.Equal(last, addrs(want...)) {
		t.Errorf("last told %v, want %v", last, want)
	}
}

// settling says another program's write is being settled: nothing is told of
// it, and the node reports itself unprotected.
func settling(t *testing.T, r *resolvConf, told <-chan []netip.Addr) {
	t.Helper()
	if !Deferred(r) {
		t.Fatalf("not settling the file:\n%s", readString(t, r.path))
	}
	if p := r.Problem(); !Unprotected(p) {
		t.Errorf("problem %v while the write goes on, want unprotected", p)
	}
	toldNothing(t, told)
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
	toldNow(t, told, renewedInPlaceServers...)
	if p := r.Problem(); p != nil {
		t.Errorf("problem %v", p)
	}
	restoredTo(t, path, r, renewedInPlace)
}

// writeInPlaceStepped truncates path, then appends renewedInPlace a line at a
// time, each just before the last would have settled. changed runs after each.
func writeInPlaceStepped(t *testing.T, r *resolvConf, told <-chan []netip.Addr, changed func()) {
	t.Helper()
	truncateFile(t, r.path)
	changed()
	bubble.Pass(r.timing.settle - time.Millisecond)
	settling(t, r, told)
	for line := range strings.Lines(renewedInPlace) {
		appendFile(t, r.path, line)
		changed()
		bubble.Pass(r.timing.settle - time.Millisecond)
		settling(t, r, told)
	}
}

// Woken by change events only: the close after the truncation wakes the
// watch, each append's close starts the settle over, and the appends are not
// lost to the managed file.
func TestResolvConfAnInPlaceWriterSettlesBeforeItIsRead(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		changes := withEvents()
		path, r, told := startInPlace(t, notified)
		writeInPlaceStepped(t, r, told, func() { changes <- false })
		bubble.Pass(time.Millisecond)
		checkInPlaceRenewal(t, path, r, told)
	})
}

// With no change events, a changed file is the only sign the write goes on:
// the poll reads the file empty, and then each part as it grows.
func TestResolvConfAPollThatReadsAnInPlaceWriteEmptyWaits(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		path, r, told := startInPlace(t, polled)
		writeInPlaceStepped(t, r, told, func() {})
		bubble.Pass(polled.check + time.Millisecond)
		checkInPlaceRenewal(t, path, r, told)
	})
}

// A writer that keeps rewriting the same content keeps the settle going:
// each rewrite is a change event that starts the settle over, though
// every read finds the same file.
func TestResolvConfARewriteOfTheSameContentKeepsTheSettleGoing(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		changes := withEvents()
		path, r, told := startInPlace(t, notified)
		for range 5 {
			overwriteInPlace(t, path, renewedInPlace)
			changes <- false
			bubble.Pass(notified.settle - time.Millisecond)
			settling(t, r, told)
		}
		bubble.Pass(time.Millisecond)
		checkInPlaceRenewal(t, path, r, told)
	})
}

// A writer that never goes quiet (another program fighting over the
// file) is taken back at the settle's cap, not when it stops.
func TestResolvConfAWriterThatNeverSettlesIsTakenBackAtTheCap(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		changes := withEvents()
		timing := resolvConfTiming{check: time.Hour, settle: 300 * time.Millisecond, settleMax: time.Second}
		path, r, told := startInPlace(t, timing)
		const period = 100 * time.Millisecond
		var last string
		for i := range int(timing.settleMax / period) {
			settlingSince := time.Duration(i) * period
			if i > 0 && !Deferred(r) {
				t.Fatalf("taken back after %v, want at the cap, %v", settlingSince, timing.settleMax)
			}
			last = fmt.Sprintf("nameserver 192.0.2.%d\n", 10+i)
			overwriteInPlace(t, path, last)
			changes <- false
			bubble.Pass(period)
		}
		takenBackWith(t, path, last)
		toldNow(t, told, "192.0.2.19")
	})
}

// A file renamed into place is complete at its first sight: the rename's
// change event takes it at once, with no settle.
func TestResolvConfAFileRenamedInIsTakenAtOnce(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		changes := withEvents()
		path, r, told := startInPlace(t, notified)
		writeFileAtomic(t, path, renewedInPlace)
		changes <- true
		synctest.Wait()
		checkInPlaceRenewal(t, path, r, told)
	})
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
	var atSetUp string
	withWatchHook(t, func(path string) { atSetUp = readString(t, path) }, nil)
	r, err := setResolvConfTimed(path, "", testSystem, resolvConfTiming{check: time.Hour, settle: time.Hour, settleMax: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Restore() })
	if atSetUp != isp {
		t.Fatalf("not watched before the take-over wrote the file; at the watch's start it held:\n%s", atSetUp)
	}
	if !managedWith(t, path, isp) {
		t.Fatalf("not taken over:\n%s", readString(t, path))
	}
}

// An apply that writes nothing (an Update with the same configuration)
// keeps the file it read as the node's own: another program's file
// renamed in between its read and its end is still renamed in, and is
// taken at once.
func TestResolvConfAFileRenamedInDuringAnApplyThatWritesNothingIsTakenAtOnce(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		changes := withEvents()
		path, r, told := startInPlace(t, notified)
		rewrite := r.rewrite
		r.rewrite = func(path string, f resolvConfFile, content []byte, capped bool) error {
			r.rewrite = rewrite
			if !bytes.Equal(content, f.content) {
				t.Error("the apply writes")
			}
			writeFileAtomic(t, path, renewedInPlace)
			changes <- true
			return nil
		}
		if err := r.Update(r.cfg); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		checkInPlaceRenewal(t, path, r, told)
	})
}

// A file another program creates at the path after the take-over wrote
// it, before the watch started, settles: the take-over's own rename
// doesn't make the empty file a renamed-in one.
func TestResolvConfAFileCreatedDuringTheTakeOverSettles(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		changes := withEvents()
		var f *os.File
		withWatchHook(t, nil, func(path string) {
			f = createAnew(t, path)
			changes <- false // the take-over's own rename and the creation, merged
		})
		path, r, told := startInPlace(t, notified)
		bubble.Pass(notified.settle - time.Millisecond)
		settling(t, r, told) // the creation is seen, empty
		finishWrite(t, f)
		changes <- false
		bubble.Pass(notified.settle - time.Millisecond)
		settling(t, r, told)
		bubble.Pass(time.Millisecond)
		checkInPlaceRenewal(t, path, r, told)
	})
}

// createAnew replaces the file at path with a new, empty one. The old one
// stays open to the test's end: were its inode free, the new file could get
// it, and would look like the node's.
func createAnew(t *testing.T, path string) *os.File {
	t.Helper()
	old, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.Close() })
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// finishWrite writes renewedInPlace into f and closes it.
func finishWrite(t *testing.T, f *os.File) {
	t.Helper()
	_, err := f.WriteString(renewedInPlace)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
}

// A file created at the path is another file than the node's before its
// first byte is written (rm then `cat >`, an editor writing a new file,
// install): the change event of its creation and the poll find it new
// and empty, and it settles like a write in place.
func TestResolvConfAFileCreatedAtThePathSettles(t *testing.T) {
	for _, tc := range []struct {
		name   string
		timing resolvConfTiming
	}{{"change events", notified}, {"poll", polled}} {
		t.Run(tc.name, func(t *testing.T) {
			fakeClock(t, func(t *testing.T) {
				changed := func() {}
				if tc.timing == notified {
					changes := withEvents()
					changed = func() { changes <- false }
				}
				path, r, told := startInPlace(t, tc.timing)
				f := createAnew(t, path)
				changed()
				bubble.Pass(tc.timing.settle - time.Millisecond)
				settling(t, r, told) // the creation is seen, empty
				finishWrite(t, f)
				changed()
				bubble.Pass(tc.timing.settle - time.Millisecond)
				settling(t, r, told)
				bubble.Pass(polled.check + time.Millisecond)
				checkInPlaceRenewal(t, path, r, told)
			})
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
			fakeClock(t, func(t *testing.T) {
				path, r, _ := startInPlace(t, timing)
				const step = 10 * time.Millisecond
				for at := time.Duration(0); at < 6200*time.Millisecond; at += step {
					if at%period == 0 {
						overwriteInPlace(t, path, renewedInPlace)
					}
					bubble.Pass(step)
					if p := r.Problem(); at >= timing.check && !Unprotected(p) {
						t.Fatalf("problem %v at %v while the writer goes on, want unprotected", p, at)
					}
				}
				bubble.Pass(timing.check + timing.settleMax + timing.hold)
				takenBackWith(t, path, renewedInPlace)
				if p := r.Problem(); p != nil {
					t.Fatalf("problem %v a hold after the writer stopped", p)
				}
			})
		})
	}
}

// An Update the watch hasn't seen a write before (no poll, and an open
// with O_TRUNC makes no change event before its close) reads the file
// itself, and leaves a write in progress to the watch: the configuration
// is the new one, the original the writer's whole file.
func TestResolvConfAnUpdateDuringAnUnseenWriteWaitsForIt(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		path, r, told := startInPlace(t, notified)
		writeThroughOneOpen(t, path, func() { updateSearch(t, r, told) })
		bubble.Pass(notified.settle - time.Millisecond)
		settling(t, r, told)
		bubble.Pass(notified.settle)
		checkUpdatedRenewal(t, path, r, told)
	})
}

// An Update while the watch settles a write leaves the rewrite to it.
func TestResolvConfAnUpdateWhileAWriteSettlesWaitsForIt(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		path, r, told := startInPlace(t, polled)
		writeThroughOneOpen(t, path, func() {
			bubble.Pass(polled.check) // read empty: a settle begins
			updateSearch(t, r, told)
			settling(t, r, told)
		})
		bubble.Pass(settled)
		checkUpdatedRenewal(t, path, r, told)
		if Deferred(r) {
			t.Error("still deferred after the settle")
		}
	})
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
	finishWrite(t, f)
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
// No write falls inside a take-back: a line written in place by a writer that
// opened the file before the take-back's last check and writes after its
// rename lands in the replaced file and is lost (RESIDUAL-RISKS.md RR5). What
// the take-back does with a write before that check is
// TestResolvConfAWriteDuringATakeBackIsNotLost's.
func TestResolvConfASlowWriterPastTheCapKeepsItsServers(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		path, r, told := startInPlace(t, polled)
		truncateFile(t, path)
		bubble.Pass(settled)
		takenBackWith(t, path, "")
		for line := range strings.Lines(renewedInPlace) {
			appendFile(t, path, line)
			bubble.Pass(settled)
		}
		takenBackWith(t, path, renewedInPlace)
		toldLast(t, told, renewedInPlaceServers...)
		restoredTo(t, path, r, renewedInPlace)
	})
}

// writingBefore is rewrite running write once, before the first rewrite
// that writes something: another program writing the file between the
// read that rewrite was rendered from and its rename.
func writingBefore(t *testing.T, rewrite func(string, resolvConfFile, []byte, bool) error, write func(path string)) func(string, resolvConfFile, []byte, bool) error {
	wrote := false
	t.Cleanup(func() {
		if !wrote {
			t.Error("no rewrite wrote the file")
		}
	})
	return func(path string, f resolvConfFile, content []byte, capped bool) error {
		if !wrote && !bytes.Equal(content, f.content) {
			wrote = true
			write(path)
		}
		return rewrite(path, f, content, capped)
	}
}

// withNewRewrite makes the next resolvConf's rewrites writingBefore's.
func withNewRewrite(t *testing.T, write func(path string)) {
	t.Helper()
	rewrite := newRewrite
	t.Cleanup(func() { newRewrite = rewrite })
	newRewrite = writingBefore(t, rewrite, write)
}

// An in-place writer's next line, written after the take-back read the
// file and before its rename (while the take-back's new file is synced),
// is not renamed over: the take-back writes nothing and tells nothing of
// the file it read, and the file settles again and is taken whole.
func TestResolvConfAWriteDuringATakeBackIsNotLost(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		path, r, told := startInPlace(t, polled)
		r.rewrite = writingBefore(t, r.rewrite, func(path string) { appendFile(t, path, "nameserver 2001:db8::7\n") })
		overwriteInPlace(t, path, "nameserver 192.0.2.7\n")
		bubble.Pass(settled)
		settling(t, r, told)
		bubble.Pass(settled)
		want := "nameserver 192.0.2.7\nnameserver 2001:db8::7\n"
		takenBackWith(t, path, want)
		toldNow(t, told, renewedInPlaceServers...)
		if p := r.Problem(); p != nil {
			t.Errorf("problem %v", p)
		}
		restoredTo(t, path, r, want)
	})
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
		appendFile(t, path, line)
		return nil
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
// disk), in place or by renaming a new file in, is still taken back at the
// settle's cap: past it, the take-back writes over whatever is there.
func TestResolvConfATakeBackAtTheCapWritesOverAWriteSinceItsRead(t *testing.T) {
	for name, renames := range map[string]bool{"in place": false, "renamed in": true} {
		t.Run(name, func(t *testing.T) {
			fakeClock(t, func(t *testing.T) {
				changes := withEvents()
				timing := resolvConfTiming{check: 20 * time.Millisecond, settle: 50 * time.Millisecond, settleMax: 300 * time.Millisecond}
				if renames {
					// A poll's pass that reads before the rename's event comes
					// judges the file in place.
					timing.check = time.Hour
				}
				path, r, _ := startInPlace(t, timing)
				writes := 0
				rewrite := r.rewrite
				r.rewrite = func(path string, f resolvConfFile, content []byte, capped bool) error {
					if !bytes.Equal(content, f.content) {
						writes++
						next := fmt.Sprintf("nameserver 192.0.2.%d\n", 10+writes)
						if renames {
							writeFileAtomic(t, path, next)
							changes <- true
						} else {
							overwriteInPlace(t, path, next)
						}
						bubble.Sleep(10 * time.Millisecond) // the take-back's new file synced meanwhile
					}
					return rewrite(path, f, content, capped)
				}
				overwriteInPlace(t, path, "nameserver 192.0.2.10\n")
				changes <- false
				bubble.Pass(timing.settleMax - time.Millisecond)
				// Not under r.mu, which the take-back may hold while it syncs.
				if parseResolvConf([]byte(readString(t, path))).managed {
					t.Fatal("written over before the cap")
				}
				bubble.Pass(timing.settle)
				if !parseResolvConf([]byte(readString(t, path))).managed {
					t.Fatalf("not taken back at the cap; %d take-backs each found the file written since their read", writes)
				}
				if writes < 2 {
					t.Errorf("%d take-backs tried, want some before the cap", writes)
				}
			})
		})
	}
}

// An Update whose rewrite finds the file changed since its read (a line
// appended by hand meanwhile) writes nothing over it: it leaves the
// configuration to the watch, which takes the file back once it settles,
// the line in the original and the update in effect.
func TestResolvConfAnUpdateOverAWriteSinceItsReadWaitsForIt(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		path, r, told := startInPlace(t, polled)
		r.rewrite = writingBefore(t, r.rewrite, func(path string) { appendFile(t, path, "nameserver 192.0.2.9\n") })
		updateSearch(t, r, told)
		settling(t, r, told)
		bubble.Pass(settled)
		want := isp + "nameserver 192.0.2.9\n"
		takenBackWith(t, path, want)
		if got := readString(t, path); !strings.Contains(got, "\nsearch other.internal\n") {
			t.Errorf("the update is lost:\n%s", got)
		}
		toldNow(t, told, "192.0.2.53", "2001:db8::53", "192.0.2.9")
		if p := r.Problem(); p != nil {
			t.Errorf("problem %v", p)
		}
		restoredTo(t, path, r, want)
	})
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
			fakeClock(t, func(t *testing.T) {
				withNewRewrite(t, func(path string) { appendFile(t, path, "nameserver 192.0.2.9\n") })
				path := filepath.Join(t.TempDir(), "resolv.conf")
				if err := os.WriteFile(path, []byte(isp), 0o644); err != nil {
					t.Fatal(err)
				}
				told := make(chan []netip.Addr, 64)
				c := testSystem
				c.Upstreams = func(a []netip.Addr) { told <- a }
				c.UpstreamsUnknown = unknown
				r, err := setResolvConfTimed(path, "", c, polled)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = r.Restore() })
				// What the agent asks right after the take-over: the file
				// isn't the node's yet.
				settling(t, r, told)
				bubble.Pass(settled)
				want := isp + "nameserver 192.0.2.9\n"
				takenBackWith(t, path, want)
				toldNow(t, told, "192.0.2.53", "2001:db8::53", "192.0.2.9")
				if p := r.Problem(); p != nil {
					t.Errorf("problem %v", p)
				}
				restoredTo(t, path, r, want)
			})
		})
	}
}

// A file created at a missing path during the take-over, still empty (a
// writer's `> file` before its first line), is not renamed over, and
// with nothing written yet it is no write of the node's own: it settles
// like any other write, not taken at once.
func TestResolvConfAFileCreatedDuringTheTakeOverOfNoFileSettles(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		withNewRewrite(t, func(path string) { overwriteInPlace(t, path, "") })
		path := filepath.Join(t.TempDir(), "resolv.conf")
		r, err := setResolvConfTimed(path, "", testSystem, polled)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Restore() })
		bubble.Pass(polled.settle - time.Millisecond)
		settling(t, r, nil)
		if got := readString(t, path); got != "" {
			t.Fatalf("written before the settle:\n%s", got)
		}
	})
}

// A line appended to the managed file by hand joins the original: it is
// told, and Restore puts it back.
func TestResolvConfAHandAppendSurvivesRestore(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		path, r, told := startInPlace(t, polled)
		appendFile(t, path, "nameserver 192.0.2.9\n")
		bubble.Pass(settled)
		want := isp + "nameserver 192.0.2.9\n"
		takenBackWith(t, path, want)
		toldNow(t, told, "192.0.2.53", "2001:db8::53", "192.0.2.9")
		restoredTo(t, path, r, want)
	})
}

// An Update left to the watch whose write then fails is not lost: Problem
// reports it.
func TestResolvConfADeferredUpdateThatFailsShowsInProblem(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	fakeClock(t, func(t *testing.T) {
		path, r, told := startInPlace(t, polled)
		dir := filepath.Dir(path)
		// The rewrite's temporary file can't be created: the rename fails.
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		writeThroughOneOpen(t, path, func() { updateSearch(t, r, told) })
		bubble.Pass(settled)
		if p := r.Problem(); !Unprotected(p) || !errors.Is(p, fs.ErrPermission) {
			t.Fatalf("after the failed rewrite: problem %v, want its cause", p)
		}
	})
}

// A rewrite that fails partway (a bind mount's write in place: the file
// truncated, then part of the new content) leaves a file that starts
// with what the node wrote before: the rest is the node's own lines, not
// another program's appended ones, and never joins the original.
func TestResolvConfAPartialRewriteIsNotTakenAsAppendedLines(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "resolv.conf") // no file: the original is empty
		c := testSystem
		c.Search = nil
		r, err := setResolvConfTimed(path, "", c, polled)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Restore() })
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
		next := c
		next.Servers = append(slices.Clone(c.Servers), netip.MustParseAddr("100.64.0.3"))
		next.Search = []string{"home.internal"}
		if err := r.Update(next); err == nil {
			t.Fatal("the injected failure is lost")
		}
		bubble.Pass(polled.check)
		if p := r.Problem(); p != nil {
			t.Fatalf("not rewritten after the failure: problem %v", p)
		}
		if m := parseResolvConf([]byte(readString(t, path))); len(m.original) != 0 {
			t.Errorf("the node's own lines joined the original: %q", m.original)
		}
		restoredTo(t, path, r, "")
	})
}

// A rewrite whose new file failed before its rename (no space for it,
// no permission) left the path as it was: a line appended by hand before
// the next rewrite is the hand's, and joins the original.
func TestResolvConfARewriteThatFailedBeforeItsRenameKeepsAHandAppend(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		path, r, told := startInPlace(t, polled)
		failed := false
		r.rewrite = func(path string, f resolvConfFile, content []byte, capped bool) error {
			if failed {
				return rewriteResolvConf(path, f, content, capped)
			}
			failed = true
			appendFile(t, path, "nameserver 192.0.2.9\n")
			return errors.New("injected: no space for the new file")
		}
		next := testSystem
		next.Search = []string{"other.internal"}
		next.Upstreams = func(a []netip.Addr) { told <- a }
		if err := r.Update(next); err == nil {
			t.Fatal("the injected failure is lost")
		}
		want := isp + "nameserver 192.0.2.9\n"
		bubble.Pass(settled)
		takenBackWith(t, path, want)
		restoredTo(t, path, r, want)
	})
}

// A rewrite in place that failed partway can end inside the original's
// lines: the original kept in memory is taken, not what is left of it.
func TestResolvConfARewriteThatFailedPartwayKeepsTheWholeOriginal(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		path, r, _ := startInPlace(t, polled)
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
		next := testSystem
		next.Search = []string{"other.internal"}
		if err := r.Update(next); err == nil {
			t.Fatal("the injected failure is lost")
		}
		bubble.Pass(settled)
		takenBackWith(t, path, isp)
		restoredTo(t, path, r, isp)
	})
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
// of space does, and raises a change event, until the returned func lets
// them succeed. It counts the rewrites tried.
func failPartway(r *resolvConf, changes chan bool, cut func(content []byte) int) (succeed func(), tries *int) {
	var succeeds atomic.Bool
	n := 0
	r.rewrite = func(path string, f resolvConfFile, content []byte, capped bool) error {
		n++
		if succeeds.Load() {
			return rewriteResolvConf(path, f, content, capped)
		}
		if err := os.WriteFile(path, content[:cut(content)], 0o644); err != nil {
			return err
		}
		changes <- false
		return partialWriteError{errors.New("injected: write failed partway")}
	}
	return func() { succeeds.Store(true) }, &n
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
			fakeClock(t, func(t *testing.T) {
				changes := withEvents()
				timing := polled
				timing.hold = time.Hour
				path, r, _ := startInPlace(t, timing)
				succeed, _ := failPartway(r, changes, tc.cut)
				next := testSystem
				next.Search = []string{"other.internal"}
				if err := r.Update(next); err == nil {
					t.Fatal("the injected failure is lost")
				}
				bubble.Pass(3 * timing.check) // retried, still failing
				if !errors.Is(r.Problem(), ErrUnprotected) {
					t.Errorf("a failing rewrite: problem %v", r.Problem())
				}
				succeed()
				bubble.Pass(timing.check)
				takenBackWith(t, path, isp)
				if p := r.Problem(); p != nil {
					t.Errorf("rewritten: problem %v", p)
				}
				restoredTo(t, path, r, isp)
			})
		})
	}
}

// A rewrite in place that keeps failing partway inside the original's
// lines leaves the original cut short in the file: Restore puts back the
// whole one held in memory. Its own change events don't make it retry at
// once: a failing write retries on the poll.
func TestResolvConfRestoreAfterARewriteFailedPartwayPutsBackTheWholeOriginal(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		changes := withEvents()
		path, r, _ := startInPlace(t, polled)
		_, tries := failPartway(r, changes, func(content []byte) int { return len(content) - len("attempts:2\n") })
		next := testSystem
		next.Search = []string{"other.internal"}
		if err := r.Update(next); err == nil {
			t.Fatal("the injected failure is lost")
		}
		const polls = 5
		bubble.Pass(polls * polled.check)
		if *tries != 1+polls {
			t.Errorf("%d rewrites tried in %d polls, want the Update's and one a poll", *tries, polls)
		}
		got := readString(t, path)
		if m := parseResolvConf([]byte(got)); !m.managed || string(m.original) == isp {
			t.Fatalf("the file is not cut inside the original:\n%s", got)
		}
		restoredTo(t, path, r, isp)
	})
}

// Restore ends the management: an Update after it fails and leaves the
// restored file alone.
func TestResolvConfAnUpdateAfterRestoreFails(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		path, r, told := startInPlace(t, polled)
		restoredTo(t, path, r, isp)
		next := testSystem
		next.Upstreams = func(a []netip.Addr) { told <- a }
		if err := r.Update(next); !errors.Is(err, errRestored) {
			t.Errorf("Update after Restore: %v, want %v", err, errRestored)
		}
		if got := readString(t, path); got != isp {
			t.Errorf("Update after Restore wrote\n%s", got)
		}
	})
}

// An empty /etc/resolv.conf is a valid configuration (the resolver then
// asks the local host): one that stays empty past the settle is the new
// original, naming no server, and Restore puts it back empty.
func TestResolvConfAnEmptyFileThatStaysIsTheOriginal(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		path, r, told := startInPlace(t, polled)
		truncateFile(t, path)
		bubble.Pass(settled)
		takenBackWith(t, path, "")
		toldNothing(t, told) // the previous upstreams are kept
		if p := r.Problem(); !errors.Is(p, ErrNoSystemUpstream) || Unprotected(p) {
			t.Errorf("problem %v, want no system upstream only", p)
		}
		restoredTo(t, path, r, "")
	})
}

// While the first read is owed, a managed file whose original was a link
// reads the link's target; an empty target is no read, since the managed
// file would record it as no original and the retries would end. The
// target filled in later is told.
func TestResolvConfAnEmptyLinkTargetIsNotAGoodRead(t *testing.T) {
	fakeClock(t, func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "real.conf")
		path := filepath.Join(dir, "resolv.conf")
		if err := os.Symlink("real.conf", path); err != nil { // dangling at setup
			t.Fatal(err)
		}
		told := make(chan []netip.Addr, 8)
		c := testSystem
		c.Upstreams, c.UpstreamsUnknown = func(a []netip.Addr) { told <- a }, true
		r, err := manageResolvConf(path, "", c)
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
		toldNow(t, told, "192.0.2.53")
		if p := r.Problem(); p != nil {
			t.Errorf("problem after a good read: %v", p)
		}
	})
}
