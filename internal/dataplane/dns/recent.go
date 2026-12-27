package dns

import (
	"sync"
	"time"
)

const (
	recentSlots = 6
	slotSeconds = 10
	// Fewer say too little: the OS asks for one name several times.
	fewestQueries = 10
)

// recentQueries counts the last minute's queries, and those of them that got
// no answer, in slots of ten seconds.
type recentQueries struct {
	mu    sync.Mutex
	slots [recentSlots]querySlot
}

type querySlot struct {
	n                 int64 // the time in slots
	asked, unanswered int
}

func (r *recentQueries) add(now time.Time, answered bool) {
	n := now.Unix() / slotSeconds
	r.mu.Lock()
	defer r.mu.Unlock()
	s := &r.slots[n%recentSlots]
	if s.n != n {
		*s = querySlot{n: n}
	}
	s.asked++
	if !answered {
		s.unanswered++
	}
}

func (r *recentQueries) mostUnanswered(now time.Time) bool {
	n := now.Unix() / slotSeconds
	r.mu.Lock()
	defer r.mu.Unlock()
	asked, unanswered := 0, 0
	for _, s := range r.slots {
		if s.n > n-recentSlots && s.n <= n {
			asked += s.asked
			unanswered += s.unanswered
		}
	}
	return asked >= fewestQueries && 2*unanswered > asked
}
