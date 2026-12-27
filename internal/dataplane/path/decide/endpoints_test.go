package decide

import (
	"testing"
	"time"
)

var redial = Redial{Min: 250 * ms, Max: 5 * time.Second}

// least draws the bottom of every range, most its top.
func least(int64) int64  { return 0 }
func most(n int64) int64 { return n - 1 }

const now = int64(time.Hour)

func after(d time.Duration) int64 { return now + int64(d) }

func TestAfterALinkComesTheNextEndpointThatIsntCoolingDown(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ended  int
		failed []int // in this order, a second apart, the last one now
		want   int
	}{
		{"the next", 0, []int{0}, 1},
		{"around the end", 2, []int{2}, 0},
		{"past one that just failed", 2, []int{0, 2}, 1},
		{"all failed: the first to be done", 1, []int{0, 2, 1}, 0},
		{"the ended one too", 1, []int{1, 0, 2}, 1},
	} {
		e := NewEndpoints([]string{"one", "one", "other"}, redial, least)
		for i, f := range tc.failed {
			e.Cool(f, after(time.Duration(i-len(tc.failed)+1)*100*ms))
		}
		if got, wait := e.LinkEnded(tc.ended, now); got != tc.want || wait != redial.Min-redial.Min/4 {
			t.Errorf("%s: endpoint %d in %v, want %d", tc.name, got, wait, tc.want)
		}
	}
}

// With nothing carrying each endpoint gets its turn, cooling down or not, after a
// wait that doubles up to the longest; a link that carried starts that over.
func TestFailedDialsGoAround(t *testing.T) {
	e := NewEndpoints([]string{"one", "one", "other"}, redial, func(n int64) int64 { return n / 2 })
	at := 0
	for i, wait := range []time.Duration{250 * ms, 500 * ms, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second} {
		if e.OthersFailed() != (i >= 2) {
			t.Errorf("after %d failures the others failed: %v", i, e.OthersFailed())
		}
		e.Cool(0, now)
		next, got := e.DialFailed(at, now)
		if next != (at+1)%3 || got != wait || e.Failures != i+1 {
			t.Errorf("failure %d of endpoint %d: %d in %v, want the next in %v", e.Failures, at, next, got, wait)
		}
		at = next
	}
	e.LinkEnded(at, now)
	if _, wait := e.DialFailed(at, now); wait != redial.Min || e.Failures != 1 {
		t.Errorf("after a link: failure %d, a wait of %v", e.Failures, wait)
	}
}

func TestAnEndpointIsntDialedWithinItsInterval(t *testing.T) {
	r := redial
	r.Interval = time.Minute
	for name, draw := range map[time.Duration]Rand{0: least, 15 * time.Second: most} {
		e := NewEndpoints([]string{"one", "other"}, r, draw)
		e.Dialed(0, now)
		if next, wait := e.LinkEnded(1, now); next != 1 || wait > time.Second {
			t.Errorf("endpoint %d in %v, want the one that wasn't dialed", next, wait)
		}
		e.Dialed(1, after(time.Second))
		if next, wait := e.DialFailed(0, after(2*time.Second)); next != 0 || wait != 58*time.Second+name {
			t.Errorf("endpoint %d in %v, want the first to be ready, a minute and %v after its dial", next, wait, name)
		}
	}
}

// Alone for 2 s, doubled per failure in a row up to 5 minutes, each spread by a
// quarter; carrying for 5 minutes ends the row.
func TestAFailedPreferredEndpointCoolsDown(t *testing.T) {
	for _, tc := range []struct {
		draw Rand
		part time.Duration // of 4
	}{{least, 3}, {most, 5}} {
		e := NewEndpoints([]string{"one", "one", "other"}, redial, tc.draw)
		cools := func(wait time.Duration) {
			t.Helper()
			e.Cool(0, now)
			e.Cool(1, now)
			wait = wait * tc.part / 4
			if i, ok := e.Preferred(2, after(wait-2)); ok {
				t.Errorf("back to %d before %v", i, wait)
			}
			if i, ok := e.Preferred(2, after(wait)); !ok || i != 0 {
				t.Errorf("%d, %v after %v, want back to the first", i, ok, wait)
			}
		}
		for _, wait := range []time.Duration{2, 4, 8, 16, 32, 64, 128, 256, 300, 300, 300, 300, 300} {
			cools(wait * time.Second)
		}
		e.Carried(0, 5*time.Minute-1)
		e.Carried(1, 5*time.Minute-1)
		cools(5 * time.Minute)
		e.Carried(0, 5*time.Minute)
		e.Carried(1, 5*time.Minute)
		cools(2 * time.Second)
	}
}

func TestOnlyAnEarlierEndpointOfAnotherTransportIsPreferred(t *testing.T) {
	r := redial
	r.Interval = time.Minute
	e := NewEndpoints([]string{"one", "other", "one", "last"}, r, least)
	for at, want := range []int{-1, 0, 1, 0} {
		if i, ok := e.Preferred(at, now); ok != (want >= 0) || ok && i != want {
			t.Errorf("from %d: %d, %v, want %d", at, i, ok, want)
		}
	}
	e.Dialed(0, now)
	if i, ok := e.Preferred(3, after(time.Second)); !ok || i != 1 {
		t.Errorf("%d, %v, want the one that may be dialed", i, ok)
	}
	e.Dialed(3, now)
	if i, ok := e.Preferred(3, after(time.Minute-1)); ok {
		t.Errorf("to %d, though the one in use, the way out, may not be dialed", i)
	}
	if _, ok := e.Preferred(3, after(time.Minute)); !ok {
		t.Error("not back once both may be dialed")
	}
}

// However often a degraded link asks, it is replaced so often an hour and so far
// apart, the first at once.
func TestReplacementsAreLimited(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    LossRedial
		draw Rand
		want []time.Duration
	}{
		{"by default", LossRedial{}, least, []time.Duration{0, 2 * time.Minute, 4 * time.Minute, 6 * time.Minute, 60 * time.Minute, 62 * time.Minute, 64 * time.Minute, 66 * time.Minute}},
		{"spread by a quarter", LossRedial{}, most, []time.Duration{0, 150 * time.Second, 300 * time.Second, 450 * time.Second, 3630 * time.Second, 3780 * time.Second, 3930 * time.Second, 4080 * time.Second}},
		{"as set", LossRedial{MinWait: 10 * time.Second, MaxPerHour: 2}, least, []time.Duration{0, 10 * time.Second, 60 * time.Minute, 60*time.Minute + 10*time.Second}},
		{"off", LossRedial{Off: true}, least, nil},
	} {
		e := NewEndpoints([]string{"one"}, redial, tc.draw)
		var got []time.Duration
		for d := time.Duration(0); d < 90*time.Minute; d += time.Second {
			if e.Replace(tc.o, after(d)) {
				got = append(got, d)
			}
		}
		if len(got) != len(tc.want) {
			t.Fatalf("%s: replaced after %v, want %v", tc.name, got, tc.want)
		}
		for i := range got {
			if off := got[i] - tc.want[i]; off < 0 || off > time.Second {
				t.Errorf("%s: replaced after %v, want %v", tc.name, got, tc.want)
				break
			}
		}
	}
}
