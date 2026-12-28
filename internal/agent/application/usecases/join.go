package usecases

import (
	"context"
	"errors"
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

// JoinCommands is a machine that is in no space and may be on its way into one; or a node,
// which ends for that. Resume comes first; the others are for any goroutine.
type JoinCommands struct {
	// Member is nil but on a node, which has no Server, KillSwitch or Run.
	Member *domain.Membership
	// Leave is SpaceCommands.GoOnIn on a node, nil where the service wouldn't go on.
	Leave func(ctx context.Context, space netmap.SpaceID) error
	// In are the spaces the machine is in.
	In     func() domain.Spaces
	Joins  ports.JoinRepository
	Server ports.JoinServer
	Log    *slog.Logger

	// KillSwitch is nil where nothing holds one, and then the rest isn't used.
	KillSwitch ports.KillSwitch
	Settings   *SettingsQuery
	Subnets    func() []netip.Prefix
	Report     ports.Report

	mu      sync.Mutex
	joining *domain.Joining // nil: no link
	// first is the way into the space that begins here, nil without one.
	first *domain.Joining
	// firstMap is Begin's.
	firstMap *netmap.Map
	// next is GoOnIn's, zero while the machine stays.
	next netmap.SpaceID
	// left: this machine was a node, whose space has ended for joining or beginning another.
	left bool
	// toggled wait for Run to have followed the kill switch.
	toggled []chan error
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

func (c *JoinCommands) askedLocked() error {
	switch {
	case c.left, c.next != (netmap.SpaceID{}):
		return domain.ErrNotRunning // the service goes on from the files
	case c.Member == nil:
		return nil
	case c.Member.ClosedOff():
		return domain.ErrClosedOff
	case c.Leave == nil:
		return domain.ErrFilesElsewhere
	}
	return nil
}

// leaveLocked has a node end first, its space to wait among the others.
func (c *JoinCommands) leaveLocked(ctx context.Context) error {
	if c.Member == nil {
		return nil
	}
	err := c.Leave(ctx, netmap.SpaceID{})
	c.left = err == nil
	return err
}

// Join returns at once, or once the node has ended; the work goes on, over restarts too,
// until a final state or StopJoin.
func (c *JoinCommands) Join(ctx context.Context, r domain.JoinRequest) (domain.JoinProgress, error) {
	fresh := domain.JoinKeys{Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.askedLocked(); err != nil {
		return domain.JoinProgress{}, err
	}
	j, err := c.joining.Join(r, c.Joins.Transports(), c.In(), fresh)
	if err != nil {
		return domain.JoinProgress{}, err
	}
	if j != c.joining {
		if err := c.Joins.Save(j); err != nil {
			return domain.JoinProgress{}, err
		}
		if err := c.leaveLocked(ctx); err != nil {
			return domain.JoinProgress{}, errors.Join(err, c.Joins.StopJoin())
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
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.joining != nil:
		return c.joining.Progress(), c.changed, nil
	case c.Member == nil:
		return domain.JoinProgress{}, nil, domain.ErrNotJoining
	case c.Member.ClosedOff():
		return domain.JoinProgress{}, nil, domain.ErrClosedOff
	}
	return domain.JoinProgress{State: domain.JoinJoined}, nil, nil
}

func (c *JoinCommands) StopJoin() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch err := c.askedLocked(); {
	case errors.Is(err, domain.ErrClosedOff), errors.Is(err, domain.ErrNotRunning):
		return err
	case c.Member != nil:
		return domain.ErrAlreadyInSpace
	}
	return c.stopLocked()
}

func (c *JoinCommands) stopLocked() error {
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

// GoOnIn gives a joining up and ends Run, for the service to go on in a space that the machine
// is in. What it made to begin one with is kept.
func (c *JoinCommands) GoOnIn(_ context.Context, space netmap.SpaceID) error {
	c.mu.Lock()
	if c.quit || c.joinedLocked() || c.next != (netmap.SpaceID{}) {
		c.mu.Unlock()
		return domain.ErrNotRunning
	}
	if err := c.stopLocked(); err != nil {
		c.mu.Unlock()
		return err
	}
	c.next = space
	c.changedLocked()
	c.mu.Unlock()
	<-c.stopped
	return nil
}

// Next is the space that Run returned for, zero for none.
func (c *JoinCommands) Next() netmap.SpaceID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.next
}

func (c *JoinCommands) joinedLocked() bool {
	return c.joining != nil && c.joining.Progress().State == domain.JoinJoined
}

// Quit turns the kill switch off and ends the service; a joining goes on at the next start.
func (c *JoinCommands) Quit(ctx context.Context) error {
	if c.KillSwitch != nil && c.Settings.KillSwitchInNoSpace().On {
		if err := c.SetKillSwitch(ctx, false); err != nil {
			return err
		}
	}
	c.mu.Lock()
	if c.joinedLocked() || c.next != (netmap.SpaceID{}) {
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

// Run returns once the machine has joined or goes on in another space, the member quit or ctx
// ends.
func (c *JoinCommands) Run(ctx context.Context) (joined, quit bool) {
	defer close(c.stopped)
	for {
		c.mu.Lock()
		toggled := c.toggled
		c.toggled = nil
		c.mu.Unlock()
		if ctx.Err() == nil {
			err := c.FollowKillSwitch(ctx) // logged, and in the status
			for _, told := range toggled {
				told <- err
			}
		}
		c.mu.Lock()
		j, changed := c.joining, c.changed
		// Even if it has just joined, once ctx ended: the next start is a node's.
		if c.quit || ctx.Err() != nil || c.joinedLocked() || c.next != (netmap.SpaceID{}) {
			defer c.mu.Unlock()
			return ctx.Err() == nil && c.joinedLocked(), c.quit
		}
		if len(c.toggled) > 0 {
			c.mu.Unlock()
			continue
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
