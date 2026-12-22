package reality

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"
)

// How long a listener waits before checking again a target whose last check failed. The
// agent retries a failed listener every few seconds; unbacked, each retry would dial the
// target from the server's address. checkBackoffMax is how late a server serves once its
// target is reachable again, and about how often a target that stays down is dialled: the
// package doc's trade-off.
var (
	checkBackoffMin = 10 * time.Second
	checkBackoffMax = 2 * time.Minute
)

// targetChecks fails a check of a target whose wait hasn't ended with the last check's
// error, without dialling.
type targetChecks struct {
	mu     sync.Mutex
	now    func() time.Time
	failed map[string]*failedCheck
}

type failedCheck struct {
	n    int // consecutive failures
	next time.Time
	err  error
}

func newTargetChecks() *targetChecks {
	return &targetChecks{now: time.Now, failed: map[string]*failedCheck{}}
}

// run doesn't count a check that failed because ctx ended: it learned nothing about the
// target.
func (c *targetChecks) run(ctx context.Context, dest string, names map[string]bool, check func() error) error {
	key := checkKey(dest, names)
	c.mu.Lock()
	if f := c.failed[key]; f != nil {
		if wait := f.next.Sub(c.now()); wait > 0 {
			c.mu.Unlock()
			return fmt.Errorf("reality: target %s: not checked again for %s after its check failed: %w", dest, wait.Round(time.Second), f.err)
		}
	}
	c.mu.Unlock()
	err := check()
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case err == nil:
		delete(c.failed, key)
	case ctx.Err() != nil:
	default:
		f := c.failed[key]
		if f == nil {
			f = &failedCheck{}
			c.failed[key] = f
		}
		f.n++
		f.err = err
		f.next = c.now().Add(checkBackoff(f.n))
	}
	return err
}

// checkBackoff is the wait after the nth failed check in a row.
func checkBackoff(n int) time.Duration {
	d := checkBackoffMin
	for i := 1; i < n && d < checkBackoffMax; i++ {
		d *= 2
	}
	d = min(d, checkBackoffMax)
	return d/2 + rand.N(d/2+1)
}

func checkKey(dest string, names map[string]bool) string {
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	slices.Sort(sorted)
	return dest + " " + strings.Join(sorted, ",")
}
