package usecases

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/netip"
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
	// Spaces has a Member on a node, which joins or begins another space by a restart, and has
	// neither Run nor what is below Joins.
	Spaces *SpaceCommands
	Joins  ports.JoinRepository
	Server ports.JoinServer
	Log    *slog.Logger

	KillSwitch ports.KillSwitch
	Settings   *SettingsQuery
	Subnets    func() []netip.Prefix
	Report     ports.Report
	following  sync.Mutex

	mu      sync.Mutex
	joining *domain.Joining // nil: no link
	// first is the way into the space that begins here, nil without one.
	first *domain.Joining
	// cancel stops the work on joining.
	cancel  context.CancelCauseFunc
	changed chan struct{} // closed at the next change of joining, or at a Quit
	quit    bool
	// restarts: Run ends for the service to go on from the files.
	restarts bool
	stopped  chan struct{} // closed once Run returned
}

// Resume goes on from what an earlier run recorded, nil for nothing.
func (c *JoinCommands) Resume(r *domain.JoinRecord) (err error) {
	c.cancel, c.changed, c.stopped = func(error) {}, make(chan struct{}), make(chan struct{})
	switch {
	case r == nil:
	case r.Link == "":
		c.first = domain.BeginSpace(*r)
	default:
		c.joining, err = domain.ResumeJoining(*r)
	}
	return err
}

// asked refuses on a node that can't join or begin another space, or is about to.
func (c *JoinCommands) asked() error {
	if c.Spaces.Member != nil && c.joining != nil {
		return domain.ErrNotRunning
	}
	return c.Spaces.asked()
}

// Join returns at once, on a node once it has ended; the work goes on, over restarts too,
// until a final state or StopJoin.
func (c *JoinCommands) Join(ctx context.Context, r domain.JoinRequest) (domain.JoinProgress, error) {
	p, err := c.join(ctx, r)
	if err == nil && c.Spaces.Member == nil && (r.ConnectOnBoot != nil || r.AllowLocalNetwork != nil) {
		if err := c.choose(domain.Choices{ConnectOnBoot: r.ConnectOnBoot, AllowLocalNetwork: r.AllowLocalNetwork}, "from", "before it left"); err != nil {
			c.Log.Warn("what the member had chosen for the machine isn't as before", "err", err)
		}
	}
	return p, err
}

func (c *JoinCommands) join(ctx context.Context, r domain.JoinRequest) (domain.JoinProgress, error) {
	fresh := domain.JoinKeys{Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.asked(); err != nil {
		return domain.JoinProgress{}, err
	}
	from := c.joining
	if s := c.Joins.Stopped(); from == nil && s != nil {
		from = domain.StoppedJoining(*s)
	}
	j, err := from.Join(r, c.Joins.Transports(), c.Spaces.All(), fresh)
	if err != nil {
		return domain.JoinProgress{}, err
	}
	if j != c.joining {
		save := func() error { return c.Joins.Save(j) }
		if c.Spaces.Member != nil {
			err = c.Spaces.Restart(ctx, save)
		} else {
			err = save()
		}
		if err != nil {
			return domain.JoinProgress{}, err
		}
		c.replaceLocked(j)
	}
	return j.Progress(), nil
}

// replaceLocked is for when the join record is another.
func (c *JoinCommands) replaceLocked(j *domain.Joining) {
	c.cancel(join.ErrWithdrawn)
	c.joining, c.first = j, nil
	c.changedLocked()
}

func (c *JoinCommands) changedLocked() {
	close(c.changed)
	c.changed = make(chan struct{})
}

// JoinProgress's channel is closed once it has changed.
func (c *JoinCommands) JoinProgress() (domain.JoinProgress, <-chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.joining != nil:
		return c.joining.Progress(), c.changed, nil
	case c.Spaces.Member == nil:
		return domain.JoinProgress{}, nil, domain.ErrNotJoining
	}
	return domain.JoinProgress{State: domain.JoinJoined}, nil, c.Spaces.Member.Asked()
}

func (c *JoinCommands) StopJoin() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.Spaces.Member; m != nil && m.Asked() != nil {
		return m.Asked()
	}
	switch {
	case c.Spaces.Member != nil, c.joinedLocked():
		return domain.ErrAlreadyInSpace
	case c.joining == nil:
		return nil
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

// endsLocked: Run ends, and once joined a node takes over.
func (c *JoinCommands) endsLocked() bool { return c.quit || c.restarts || c.joinedLocked() }

// Quit turns the kill switch off and ends the service; a joining goes on at the next start.
// One that can't be removed fails it, for the machine would stay blocked.
func (c *JoinCommands) Quit(ctx context.Context) error {
	if err := c.SetKillSwitch(ctx, false); err != nil {
		return err
	}
	return c.end(&c.quit, nil, func() error { return nil })
}

// Restart writes and ends Run, for the service to go on from the files: in another space, so
// it takes the join request back.
func (c *JoinCommands) Restart(_ context.Context, write func() error) error {
	return c.end(&c.restarts, join.ErrWithdrawn, write)
}

func (c *JoinCommands) end(how *bool, why error, write func() error) error {
	c.mu.Lock()
	if c.endsLocked() {
		c.mu.Unlock()
		return domain.ErrNotRunning
	}
	if err := write(); err != nil {
		c.mu.Unlock()
		return err
	}
	*how = true
	c.cancel(why)
	c.changedLocked()
	c.mu.Unlock()
	<-c.stopped
	return nil
}

// Run returns once the machine has joined, the member had it end or ctx ends. The service
// goes on from the files if it restarts.
func (c *JoinCommands) Run(ctx context.Context) (restarts, quit bool) {
	defer close(c.stopped)
	for {
		c.mu.Lock()
		j, changed := c.joining, c.changed
		// Even if it has just joined, once ctx ended: the next start is a node's.
		if ctx.Err() != nil || c.endsLocked() {
			defer c.mu.Unlock()
			return ctx.Err() == nil && (c.restarts || c.joinedLocked()), c.quit
		}
		if j == nil || j.Progress().State.Final() {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-changed:
			}
			continue
		}
		work, cancel := context.WithCancelCause(ctx)
		c.cancel = cancel
		c.mu.Unlock()
		c.pursue(work, j)
		cancel(nil)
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
	m, err := c.Server.FirstMap(ctx, j.Link(), j.Record(), *approval, func(linked bool) { c.move(j, func() { j.MapFailed(linked, time.Now()) }) })
	if err != nil {
		return fmt.Errorf("the first map: %w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.joining != j || c.quit || c.restarts {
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
	// Its connections are closed before the tunnel opens another.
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
				c.move(j, func() { j.Dialed(n.Failed, n.Refused, time.Now()) })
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
