package decide

import (
	"math/rand/v2"
	"testing"
	"time"
)

func TestHop(t *testing.T) {
	const hold = 10 * time.Second
	r1, r2, r3 := "r1", "r2", "r3"
	up := func(hop string, upFor time.Duration) Candidate[string] {
		return Candidate[string]{Hop: hop, Up: true, UpFor: upFor, Linked: true}
	}
	down := func(hop string) Candidate[string] { return Candidate[string]{Hop: hop, Linked: true} }
	failed := func(hop string, at int64) Candidate[string] {
		return Candidate[string]{Hop: hop, Up: true, UpFor: time.Hour, Linked: true, Failed: at}
	}
	none := ""

	const lead, follow = false, true
	for _, tc := range []struct {
		name              string
		follows           bool
		current, followed string
		cands             []Candidate[string]
		want              string
	}{
		{"first up in priority order", lead, none, none, []Candidate[string]{down(r1), up(r2, 0), up(r3, hold)}, r2},
		{"keeps the current hop while it is up", lead, r2, none, []Candidate[string]{up(r1, hold-1), up(r2, 0)}, r2},
		{"returns to an earlier hop after the hold-down", lead, r3, none, []Candidate[string]{up(r1, hold), up(r2, hold), up(r3, hold)}, r1},
		{"not to one the peer is out of reach through", lead, r3, none, []Candidate[string]{failed(r1, 1), up(r2, hold), up(r3, hold)}, r2},
		{"leaves a current hop that went down", lead, r1, none, []Candidate[string]{down(r1), up(r2, 0)}, r2},
		{"leaves a current hop that failed", lead, r1, none, []Candidate[string]{failed(r1, 1), up(r2, 0)}, r2},
		{"a follower follows", follow, r1, r2, []Candidate[string]{up(r1, hold), up(r2, 0)}, r2},
		{"not onto a hop that is down here", follow, r1, r2, []Candidate[string]{up(r1, hold), down(r2)}, r1},
		{"a follower never returns on its own", follow, r2, none, []Candidate[string]{up(r1, time.Hour), up(r2, 0)}, r2},
		{"a follower leaves a hop that went down", follow, r2, none, []Candidate[string]{up(r1, 0), down(r2)}, r1},
		{"with nothing working, the one that failed longest ago", lead, r1, none, []Candidate[string]{failed(r1, 9), failed(r2, 5), down(r3)}, r2},
		{"tries a link not proven yet", lead, none, none, []Candidate[string]{{Hop: r1}, down(r2)}, r2},
		{"nothing usable", lead, r1, none, []Candidate[string]{{Hop: r1}}, none},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Hop(hold, tc.current, tc.followed, tc.follows, tc.cands); got != tc.want {
				t.Fatalf("picked %s, want %s", got, tc.want)
			}
		})
	}
}

// A primary that comes and goes: traffic returns to it only once it has
// been up for the hold-down, then and not later, and leaves it only when it
// goes down.
func TestHopHysteresis(t *testing.T) {
	const hold = 10 * time.Second
	r1, r2 := "r1", "r2"
	rng := rand.New(rand.NewPCG(1, 2))
	backup := Candidate[string]{Hop: r2, Up: true, UpFor: time.Hour, Linked: true}
	current := r2
	primary := Candidate[string]{Hop: r1, Linked: true}
	returns, leaves := 0, 0
	for step := range 20000 {
		// Runs of up and down average 10 s in 500 ms steps: some outlast
		// the hold-down, most don't.
		if rng.IntN(20) == 0 {
			primary.Up = !primary.Up
			primary.UpFor = 0
		} else if primary.Up {
			primary.UpFor += 500 * time.Millisecond
		}
		got := Hop(hold, current, "", false, []Candidate[string]{primary, backup})
		switch got {
		case current:
			if current == r2 && primary.Up && primary.UpFor >= hold {
				t.Fatalf("step %d: stayed on the backup with the primary up for %v", step, primary.UpFor)
			}
			if current == r1 && !primary.Up {
				t.Fatalf("step %d: stayed on a primary that is down", step)
			}
		case r1:
			if !primary.Up || primary.UpFor < hold {
				t.Fatalf("step %d: returned to the primary after %v up", step, primary.UpFor)
			}
			returns++
		default:
			if primary.Up {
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

func TestFastest(t *testing.T) {
	const hold = 20 * time.Second
	young := func(hop string) Candidate[string] { return Candidate[string]{Hop: hop, Up: true, UpFor: hold - 1} }
	settled := func(hop string) Candidate[string] { return Candidate[string]{Hop: hop, Up: true, UpFor: hold} }
	down := func(hop string) Candidate[string] { return Candidate[string]{Hop: hop, Linked: true} }
	for _, tc := range []struct {
		name    string
		current string
		cands   []Candidate[string]
		trips   []int64 // in ms, by the candidates' order; 0: none
		want    string  // "": all stays
	}{
		{"a faster one", "a", []Candidate[string]{settled("a"), young("b"), young("c")}, []int64{200, 150, 120}, "c"},
		{"not by a fifth", "a", []Candidate[string]{young("a"), young("b")}, []int64{200, 160}, ""},
		{"by a fifth", "a", []Candidate[string]{young("a"), young("b")}, []int64{200, 159}, "b"},
		{"not by 20 ms", "a", []Candidate[string]{young("a"), young("b")}, []int64{50, 30}, ""},
		{"by 20 ms", "a", []Candidate[string]{young("a"), young("b")}, []int64{50, 29}, "b"},
		{"the first gave no trip", "a", []Candidate[string]{young("a"), young("b")}, []int64{0, 30}, ""},
		{"the first is down", "b", []Candidate[string]{down("a"), young("b"), young("c")}, []int64{10, 100, 20}, "c"},
		{"back to the first while the links are new", "b", []Candidate[string]{young("a"), young("b")}, []int64{50, 50}, "a"},
		{"not once the current one is settled", "b", []Candidate[string]{young("a"), settled("b")}, []int64{50, 50}, ""},
		{"none works", "a", []Candidate[string]{down("a"), down("b")}, []int64{50, 10}, ""},
	} {
		trips := map[string]int64{}
		for i, ms := range tc.trips {
			if ms != 0 {
				trips[tc.cands[i].Hop] = ms * int64(time.Millisecond)
			}
		}
		got, move := Fastest(hold, tc.current, tc.cands, trips)
		if move != (tc.want != "") || move && got != tc.want {
			t.Errorf("%s: %q, %v, want %q", tc.name, got, move, tc.want)
		}
	}
}
