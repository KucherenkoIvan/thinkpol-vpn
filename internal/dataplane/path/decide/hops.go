package decide

import "time"

type Candidate[ID comparable] struct {
	Hop ID
	// Up: a link to Hop was answered and hasn't closed since. UpFor is how long
	// it has been up without a gap.
	Up     bool
	UpFor  time.Duration
	Linked bool  // a link exists, up or not yet proven
	Failed int64 // when the destination was last found out of reach through it; 0: it isn't
}

func (c Candidate[ID]) Works() bool { return c.Up && c.Failed == 0 }

// Hop follows the priority order with hysteresis: an earlier hop takes
// over only once its link has been up for hold, so a flapping one doesn't pull
// traffic back and forth. A follower takes the hop the leader's packets come
// through (followed) and never returns on its own; a leader takes the
// follower's only once its own went silent. With nothing working, the hop that
// failed longest ago is tried. The zero id: no hop is linked.
func Hop[ID comparable](hold time.Duration, current, followed ID, follows bool, cands []Candidate[ID]) ID {
	for _, c := range cands {
		if c.Hop == followed && c.Works() {
			return c.Hop
		}
	}
	for i, c := range cands {
		if c.Hop != current || !c.Works() {
			continue
		}
		if !follows {
			for _, better := range cands[:i] {
				if better.Works() && better.UpFor >= hold {
					return better.Hop
				}
			}
		}
		return current
	}
	var oldest, linked Candidate[ID]
	for _, c := range cands {
		switch {
		case c.Works():
			return c.Hop
		case c.Up && (!oldest.Up || c.Failed < oldest.Failed):
			oldest = c
		case c.Linked && !linked.Linked:
			linked = c
		}
	}
	if oldest.Up {
		return oldest.Hop
	}
	return linked.Hop
}

// The fastest hop goes first if its trip is shorter than the first one's by a
// fifth and by fasterBy.
const fasterBy = 20 * time.Millisecond

// Fastest is the hop to put first and move to by the shortest trip measured through
// each, false to leave both as they are.
func Fastest[ID comparable](hold time.Duration, current ID, cands []Candidate[ID], trips map[ID]int64) (ID, bool) {
	var first, best, none ID
	var limit int64
	settled := false
	for _, c := range cands {
		trip, ok := trips[c.Hop]
		settled = settled || c.Hop == current && c.UpFor >= hold
		switch {
		case !c.Works():
		case first == none:
			if !ok {
				return none, false // nothing to compare with: if it broke, failover sees to it
			}
			first, best, limit = c.Hop, c.Hop, trip-max(trip/5, int64(fasterBy))
		case ok && trip < limit:
			best, limit = c.Hop, trip
		}
	}
	// Back to the first is failover's, after the hold-down, unless the links have
	// just come up and another was sooner.
	return best, best != first || best != current && !settled && best != none
}
