package path

import (
	"math/rand/v2"
	"testing"
	"time"
)

func TestSelectHop(t *testing.T) {
	const hold = 10 * time.Second
	r1, r2, r3 := NodeID{1}, NodeID{2}, NodeID{3}
	up := func(hop NodeID, upFor time.Duration) candidate {
		return candidate{hop: hop, up: true, upFor: upFor, linked: true}
	}
	down := func(hop NodeID) candidate { return candidate{hop: hop, linked: true} }
	failed := func(hop NodeID, at int64) candidate {
		return candidate{hop: hop, up: true, upFor: time.Hour, linked: true, failed: at}
	}
	none := NodeID{}

	const lead, follow = false, true
	for _, tc := range []struct {
		name              string
		follows           bool
		current, followed NodeID
		cands             []candidate
		want              NodeID
	}{
		{"first up in priority order", lead, none, none, []candidate{down(r1), up(r2, 0), up(r3, hold)}, r2},
		{"keeps the current hop while it is up", lead, r2, none, []candidate{up(r1, hold-1), up(r2, 0)}, r2},
		{"returns to an earlier hop after the hold-down", lead, r3, none, []candidate{up(r1, hold), up(r2, hold), up(r3, hold)}, r1},
		{"not to one the peer is out of reach through", lead, r3, none, []candidate{failed(r1, 1), up(r2, hold), up(r3, hold)}, r2},
		{"leaves a current hop that went down", lead, r1, none, []candidate{down(r1), up(r2, 0)}, r2},
		{"leaves a current hop that failed", lead, r1, none, []candidate{failed(r1, 1), up(r2, 0)}, r2},
		{"a follower follows", follow, r1, r2, []candidate{up(r1, hold), up(r2, 0)}, r2},
		{"not onto a hop that is down here", follow, r1, r2, []candidate{up(r1, hold), down(r2)}, r1},
		{"a follower never returns on its own", follow, r2, none, []candidate{up(r1, time.Hour), up(r2, 0)}, r2},
		{"a follower leaves a hop that went down", follow, r2, none, []candidate{up(r1, 0), down(r2)}, r1},
		{"with nothing working, the one that failed longest ago", lead, r1, none, []candidate{failed(r1, 9), failed(r2, 5), down(r3)}, r2},
		{"tries a link not proven yet", lead, none, none, []candidate{{hop: r1}, down(r2)}, r2},
		{"nothing usable", lead, r1, none, []candidate{{hop: r1}}, none},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := selectHop(hold, tc.current, tc.followed, tc.follows, tc.cands); got != tc.want {
				t.Fatalf("picked %s, want %s", got, tc.want)
			}
		})
	}
}

// A primary that comes and goes: traffic returns to it only once it has
// been up for the hold-down, then and not later, and leaves it only when it
// goes down.
func TestSelectHopHysteresis(t *testing.T) {
	const hold = 10 * time.Second
	r1, r2 := NodeID{1}, NodeID{2}
	rng := rand.New(rand.NewPCG(1, 2))
	backup := candidate{hop: r2, up: true, upFor: time.Hour, linked: true}
	current := r2
	primary := candidate{hop: r1, linked: true}
	returns, leaves := 0, 0
	for step := range 20000 {
		// Runs of up and down average 10 s in 500 ms steps: some outlast
		// the hold-down, most don't.
		if rng.IntN(20) == 0 {
			primary.up = !primary.up
			primary.upFor = 0
		} else if primary.up {
			primary.upFor += 500 * time.Millisecond
		}
		got := selectHop(hold, current, NodeID{}, false, []candidate{primary, backup})
		switch {
		case got == current:
			if current == r2 && primary.up && primary.upFor >= hold {
				t.Fatalf("step %d: stayed on the backup with the primary up for %v", step, primary.upFor)
			}
			if current == r1 && !primary.up {
				t.Fatalf("step %d: stayed on a primary that is down", step)
			}
		case got == r1:
			if !primary.up || primary.upFor < hold {
				t.Fatalf("step %d: returned to the primary after %v up", step, primary.upFor)
			}
			returns++
		default:
			if primary.up {
				t.Fatalf("step %d: left the primary while it was up", step)
			}
			leaves++
		}
		current = got
	}
	if returns == 0 || leaves == 0 {
		t.Fatalf("%d returns and %d departures: the run tested nothing", returns, leaves)
	}
	t.Logf("%d returns to the primary, %d departures", returns, leaves)
}
