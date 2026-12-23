//go:build linux && !android

package dns

import (
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// These run the watch on the kernel's change events, by the real clock: they
// wait for what the watch tells.

// soon is notified with a settle short enough to wait out. A stall can't
// break it: the files here are renamed in whole.
var soon = resolvConfTiming{check: time.Hour, settle: 20 * time.Millisecond, settleMax: time.Hour}

// notifiedLate takes back only what needs no settle.
var notifiedLate = resolvConfTiming{check: time.Hour, settle: time.Hour, settleMax: time.Hour}

// renewalTaken waits until renewedInPlace's servers are told, and says that
// nothing else was, that the file is taken back, and that it is put back.
func renewalTaken(t *testing.T, path string, r *resolvConf, told <-chan []netip.Addr) {
	t.Helper()
	select {
	case got := <-told:
		if !slices.Equal(got, addrs(renewedInPlaceServers...)) {
			t.Errorf("told %v, want %v", got, renewedInPlaceServers)
		}
	case <-time.After(time.Minute):
		t.Fatal("told nothing")
	}
	takenBackWith(t, path, renewedInPlace)
	if p := r.Problem(); p != nil {
		t.Errorf("problem %v", p)
	}
	restoredTo(t, path, r, renewedInPlace)
	toldNothing(t, told)
}

// The settle is an hour: the file is taken by its rename's event.
func TestResolvConfTheKernelsRenameEventTakesAFileAtOnce(t *testing.T) {
	path, r, told := startInPlaceFrom(t, isp, notifiedLate)
	writeFileAtomic(t, path, renewedInPlace)
	renewalTaken(t, path, r, told)
}

// Another program's file renamed in after the take-over wrote the file,
// but before the watch started, is not lost to the poll: its event and
// the take-over's own are one signal, no rename, so it settles.
func TestResolvConfAFileRenamedInDuringTheTakeOverIsSeen(t *testing.T) {
	withWatchHook(t, nil, func(path string) { writeFileAtomic(t, path, renewedInPlace) })
	path, r, told := startInPlaceFrom(t, isp, soon)
	renewalTaken(t, path, r, told)
}

// Another program's file written before the take-over and only renamed
// in during it, right after the take-over's own rename: inotify merges
// the two IN_MOVED_TO events (the same watch, mask and name; the cookie
// isn't compared), so the queued events look like the take-over's own
// write alone. The file still settles, not waiting for the poll.
func TestResolvConfAFileRenamedInRightAfterTheTakeOverRenameIsSeen(t *testing.T) {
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
	path, r, told := startInPlaceFrom(t, isp, soon)
	renewalTaken(t, path, r, told)
}

// A take-over over the node's own file (left by a crash) writes nothing,
// so a file another program renames in during it is no write of the
// take-over's: the watch's start signals it, and it settles.
func TestResolvConfAFileRenamedInDuringATakeOverThatWritesNothingIsSeen(t *testing.T) {
	atStart := signalledAtStart(t, func(path string) { writeFileAtomic(t, path, renewedInPlace) })
	own := string(render(testSystem, []byte(isp), ""))
	path, r, told := startInPlaceFrom(t, own, soon)
	if !atStart() {
		t.Error("the watch's start signalled nothing: the file renamed in was taken for the take-over's own write")
	}
	renewalTaken(t, path, r, told)
}

// The take-over's own write, the watch being set up before it, raises
// no signal: the watch doesn't read it as another program's write, and a
// file renamed in right after the take-over, before the watch's first
// read, is taken at once (a pending signal for the take-over's own write
// would make it settle). The watch is held, not yet reading, in the
// first tell of the upstreams until the file is renamed in.
func TestResolvConfAFileRenamedInRightAfterTheTakeOverIsTakenAtOnce(t *testing.T) {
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
	r, err := setResolvConfTimed(path, "", c, notifiedLate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Restore() })
	select {
	case <-held:
	case <-time.After(time.Minute):
		t.Fatal("the watch never told the take-over's upstreams")
	}
	writeFileAtomic(t, path, renewedInPlace)
	close(renamedIn)
	if first := <-told; !slices.Equal(first, addrs("192.0.2.53", "2001:db8::53")) {
		t.Errorf("first told %v, want the take-over's", first)
	}
	renewalTaken(t, path, r, told)
}

// signalledAtStart says whether the start of a resolv.conf's watch signalled a
// change: changes were queued during the take-over that weren't its own.
// started, if set, runs with the file's path before the real start.
func signalledAtStart(t *testing.T, started func(path string)) func() bool {
	t.Helper()
	signalled := false
	watch := watchResolvConf
	t.Cleanup(func() { watchResolvConf = watch })
	watchResolvConf = func(path string) (func(int) <-chan bool, func()) {
		start, closeWatch := watch(path)
		return func(own int) <-chan bool {
			if started != nil {
				started(path)
			}
			ch := start(own)
			select {
			case renamed := <-ch:
				signalled = true
				ch2 := make(chan bool, 1)
				ch2 <- renamed
				return ch2
			default:
				return ch
			}
		}, closeWatch
	}
	return func() bool { return signalled }
}

// The take-over's own write is no change: its event came before the start,
// which leaves it out.
func TestResolvConfTheTakeOverOwnWriteIsNoChange(t *testing.T) {
	atStart := signalledAtStart(t, nil)
	path, r, _ := startInPlaceFrom(t, isp, notifiedLate)
	if atStart() {
		t.Error("a change signal after the take-over, want none: its own write is no change")
	}
	if p := r.Problem(); p != nil {
		t.Errorf("problem %v", p)
	}
	takenBackWith(t, path, isp)
}
