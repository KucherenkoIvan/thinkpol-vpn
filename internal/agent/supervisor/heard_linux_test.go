//go:build linux && !android

package supervisor

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// Heard is told of everything a test may be waiting for, by a write: the
// supervisor's log (it logs after each change of a worker's info), its
// workers' output, and what the tests' own sockets receive.
var Heard = &heard{again: make(chan struct{})}

type heard struct {
	mu    sync.Mutex
	again chan struct{}
}

func (h *heard) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	close(h.again)
	h.again = make(chan struct{})
	return len(p), nil
}

// Until checks cond now and each time something is heard, until it holds.
func (h *heard) Until(timeout time.Duration, cond func() error) error {
	expired := time.After(timeout)
	for {
		h.mu.Lock()
		again := h.again
		h.mu.Unlock()
		err := cond()
		if err == nil {
			return nil
		}
		select {
		case <-again:
		case <-expired:
			return fmt.Errorf("not within %v: %w", timeout, err)
		}
	}
}

func Await(t *testing.T, timeout time.Duration, what string, cond func() error) {
	t.Helper()
	if err := Heard.Until(timeout, cond); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// PollKernel is for what the kernel changes and tells nobody of: nftables
// counters, a neighbour entry learned, a space's table rewritten in the
// space's own namespace, a user's processes and sockets.
func PollKernel(t *testing.T, timeout time.Duration, what string, cond func() error) {
	t.Helper()
	for deadline := time.Now().Add(timeout); ; {
		err := cond()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", what, err)
		}
		time.Sleep(20 * time.Millisecond) //nolint:forbidigo // see above
	}
}
