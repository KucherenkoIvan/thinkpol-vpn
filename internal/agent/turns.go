package agent

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
)

// turns are a member's requests on their way to the goroutine that runs the node.
type turns struct {
	queue chan turn
	// stopped is closed once the node's adapter returned.
	stopped chan struct{}
}

// turn's done has room for the outcome.
type turn struct {
	do   func(ctx context.Context) error
	done chan<- error
}

func newTurns() turns { return turns{queue: make(chan turn), stopped: make(chan struct{})} }

func (t turns) Take(ctx context.Context, do func(ctx context.Context) error) (<-chan error, error) {
	done := make(chan error, 1)
	select {
	case t.queue <- turn{do: do, done: done}:
		return done, nil
	case <-t.stopped:
		return nil, ports.ErrNotRunning
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (t turns) Ended() { <-t.stopped }
