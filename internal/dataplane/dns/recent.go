package dns

import (
	"sync"
	"time"
)

const (
	recentSlots = 6
	slotSeconds = 10
	// One name that nobody can answer, asked again and again by the OS, stays
	// below it.
	fewestQuestions = 10
)

// recentQuestions counts the last minute's questions, and those of them that got
// no answer, in slots of ten seconds.
type recentQuestions struct {
	mu    sync.Mutex
	slots [recentSlots]questionSlot
}

type questionSlot struct {
	n                 int64 // the time in slots
	asked, unanswered int
}

func (r *recentQuestions) add(now time.Time, answered bool) {
	n := now.Unix() / slotSeconds
	r.mu.Lock()
	defer r.mu.Unlock()
	s := &r.slots[n%recentSlots]
	if s.n != n {
		*s = questionSlot{n: n}
	}
	s.asked++
	if !answered {
		s.unanswered++
	}
}

func (r *recentQuestions) mostUnanswered(now time.Time) bool {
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
	return asked >= fewestQuestions && 2*unanswered > asked
}
