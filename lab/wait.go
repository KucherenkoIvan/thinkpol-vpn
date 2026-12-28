package lab

import (
	"testing"
	"time"
)

// Eventually polls cond until it returns nil, and fails the test with the
// last error once timeout has passed. It is for what a process in a node
// never announces: the lab sees nodes through commands it runs in them.
func Eventually(t testing.TB, timeout time.Duration, cond func() error) {
	t.Helper()
	start := time.Now()
	for {
		err := cond()
		if err == nil {
			return
		}
		if time.Since(start) > timeout {
			t.Fatalf("not within %s: %v", timeout, err)
		}
		PollPause(start)
	}
}

// PollPause is the time between two polls of a wait that began at start: a fifth of the
// wait so far, from 0.1 to 1 s. Each poll is a process in a node, and together they took
// more of a full run's CPU than anything else.
func PollPause(start time.Time) {
	time.Sleep(min(max(time.Since(start)/5, 100*time.Millisecond), time.Second))
}
