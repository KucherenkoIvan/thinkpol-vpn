package usecases

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// JoinCommands is a machine that is in no space and may be on its way into one. Resume
// comes first; the others are for any goroutine.
type JoinCommands struct {
	// Member is nil but on a node, which only refuses.
	Member *domain.Membership
	Joins  ports.JoinRepository
	Server ports.JoinServer
	Log    *slog.Logger

	mu      sync.Mutex
	joining *domain.Joining // nil: no link
	// first is the way into the space that begins here, nil without one.
	first *domain.Joining
	// cancel stops the work on joining.
	cancel  context.CancelFunc
	changed chan struct{} // closed at the next change of joining, or at a Quit
	quit    bool
	stopped chan struct{} // closed once Run returned
}

// Resume goes on from what an earlier run recorded, nil for nothing.
func (c *JoinCommands) Resume(r *domain.JoinRecord) (err error) {
	c.cancel, c.changed, c.stopped = func() {}, make(chan struct{}), make(chan struct{})
	switch {
	case r == nil:
	case r.Link == "":
		c.first = domain.BeginSpace(*r)
	default:
		c.joining, err = domain.ResumeJoining(*r)
	}
	return err
}

// Join returns at once; the work goes on, over restarts too, until a final state
// or StopJoin.
func (c *JoinCommands) Join(r domain.JoinRequest) (domain.JoinProgress, error) {
	if err := c.Member.AskedToJoin(); err != nil {
		return domain.JoinProgress{}, err
	}
	fresh := domain.JoinKeys{Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	c.mu.Lock()
	defer c.mu.Unlock()
	j, err := c.joining.Join(r, c.Joins.Transports(), fresh)
	if err != nil {
		return domain.JoinProgress{}, err
	}
	if j != c.joining {
		if err := c.Joins.Save(j); err != nil {
			return domain.JoinProgress{}, err
		}
		c.replaceLocked(j)
	}
	return j.Progress(), nil
}

// replaceLocked is for when the join record is another.
func (c *JoinCommands) replaceLocked(j *domain.Joining) {
	c.cancel()
	c.joining, c.first = j, nil
	c.changedLocked()
}

func (c *JoinCommands) changedLocked() {
	close(c.changed)
	c.changed = make(chan struct{})
}

// JoinProgress's channel is closed once it has changed.
func (c *JoinCommands) JoinProgress() (domain.JoinProgress, <-chan struct{}, error) {
	switch err := c.Member.AskedToJoin(); {
	case errors.Is(err, domain.ErrAlreadyInSpace):
		return domain.JoinProgress{State: domain.JoinJoined}, nil, nil
	case err != nil:
		return domain.JoinProgress{}, nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.joining == nil {
		return domain.JoinProgress{}, nil, domain.ErrNotJoining
	}
	return c.joining.Progress(), c.changed, nil
}

func (c *JoinCommands) StopJoin() error {
	if err := c.Member.AskedToJoin(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.joining == nil:
		return nil
	case c.joinedLocked():
		return domain.ErrAlreadyInSpace
	}
	if err := c.Joins.StopJoin(); err != nil {
		return err
	}
	c.replaceLocked(nil)
	return nil
}

func (c *JoinCommands) joinedLocked() bool {
	return c.joining != nil && c.joining.Progress().State == domain.JoinJoined
}

// Quit ends the service; a joining goes on at the next start.
func (c *JoinCommands) Quit(context.Context) error {
	c.mu.Lock()
	if c.joinedLocked() {
		c.mu.Unlock()
		return domain.ErrNotRunning // a node takes over
	}
	c.quit = true
	c.cancel()
	c.changedLocked()
	c.mu.Unlock()
	<-c.stopped
	return nil
}

// Run returns once the machine has joined, the member quit or ctx ends.
func (c *JoinCommands) Run(ctx context.Context) (joined, quit bool) {
	defer close(c.stopped)
	for {
		c.mu.Lock()
		j, changed := c.joining, c.changed
		// Even if it has just joined, once ctx ended: the next start is a node's.
		if c.quit || ctx.Err() != nil || c.joinedLocked() {
			defer c.mu.Unlock()
			return ctx.Err() == nil && c.joinedLocked(), c.quit
		}
		if j == nil || j.Progress().State.Final() {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-changed:
			}
			continue
		}
		work, cancel := context.WithCancel(ctx)
		c.cancel = cancel
		c.mu.Unlock()
		c.pursue(work, j)
		cancel()
	}
}

// pursue returns once j is over, or ctx ends.
func (c *JoinCommands) pursue(ctx context.Context, j *domain.Joining) {
	for {
		err := c.attempt(ctx, j)
		if state := j.Progress().State; state.Final() {
			c.Log.Info("joining a space is over", "state", state)
			return
		}
		if ctx.Err() != nil {
			return
		}
		wait := j.Failed()
		c.Log.Warn("joining a space failed, trying again", "in", wait, "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait/2 + rand.N(wait)): //nolint:gosec // spread, not a secret
		}
	}
}

// move has j take what happened, then records and shows what became of it. Only the
// goroutine that pursues j moves it, and not once it was replaced.
func (c *JoinCommands) move(j *domain.Joining, happened func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.joining != j {
		return
	}
	kept, shown := j.Record().Kept, j.Progress()
	happened()
	if j.Record().Kept != kept {
		if err := c.Joins.Save(j); err != nil {
			c.Log.Error("joining a space: whether the server has the join request isn't recorded", "err", err)
		}
	}
	if j.Progress() != shown {
		c.changedLocked()
	}
}

// attempt's error is why j isn't over yet.
func (c *JoinCommands) attempt(ctx context.Context, j *domain.Joining) error {
	approval, err := c.ask(ctx, j)
	if err != nil || approval == nil {
		return err
	}
	m, err := c.Server.FirstMap(ctx, j.Link(), j.Record(), *approval)
	if err != nil {
		return fmt.Errorf("the first map: %w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.joining != j || c.quit {
		return context.Canceled
	}
	if err := c.Joins.MakeNode(j, approval.Node, m); err != nil {
		return err
	}
	j.Joined()
	c.changedLocked()
	return nil
}

// ask returns the server's approval, or nil once j is over without one.
func (c *JoinCommands) ask(ctx context.Context, j *domain.Joining) (*join.Approval, error) {
	c.move(j, func() { j.Ask(time.Now()) })
	if j.Progress().State.Final() {
		return nil, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	news, stopped := make(chan ports.JoinNews, 16), make(chan error, 1)
	link, record := j.Link(), j.Record()
	go func() { stopped <- c.Server.Ask(ctx, link, record, news) }()
	// Its connections are closed before the tunnel opens one with the same secret.
	running := true
	defer func() {
		cancel()
		if running {
			<-stopped
		}
	}()
	timer := time.NewTimer(time.Until(j.Deadline()))
	defer timer.Stop()
	for !j.Progress().State.Final() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case err := <-stopped:
			running = false
			return nil, err
		case <-timer.C:
			c.move(j, j.Passed)
		case n := <-news:
			if n.Answer == nil {
				c.move(j, func() { j.Dialed(n.Refused, time.Now()) })
				continue
			}
			c.move(j, func() { j.Answered(n.Answer.Outcome) })
			switch n.Answer.Outcome {
			case join.Approved:
				return n.Answer.Approval, nil
			case join.Kept:
				timer.Reset(time.Until(j.Deadline()))
				code := j.Progress().JoinCode
				if code == "" {
					code = c.Server.Code(j.Link(), j.Record())
				}
				c.move(j, func() { j.Wait(code) })
			}
		}
	}
	return nil, nil
}
