package usecases

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// DeviceCommands is what a member asks of a device, from any goroutine.
type DeviceCommands struct {
	MapCommands
	Turns ports.Turns
	// Record is nil where a restart goes by the configuration.
	Record ports.ConnectRecord
	Plane  ports.DataPlane
	View   ports.View
	// KillSwitch and Host are nil in a server's worker.
	KillSwitch ports.KillSwitch
	Host       ports.Host
	// Space is nil where the service wouldn't go on in no space.
	Space ports.SpaceRepository

	// recording is held over the record's writes; taken is the connect choice that the
	// node last took.
	recording sync.Mutex
	taken     bool
	entered   bool
}

// LoopCommands is a device's commands for the goroutine that runs the node, which no member
// asks for.
type LoopCommands DeviceCommands

// Begin starts a device that is meant to be up and has a place in its map. Its error ends
// the node: one that can't carry its first map shouldn't look up. Any later start that
// fails is tried again.
func (l *LoopCommands) Begin(ctx context.Context) error {
	c := (*DeviceCommands)(l)
	c.enterHost(ctx)
	if c.Conn.State() != domain.ConnectionStarting {
		return nil
	}
	err := c.start(ctx)
	if err != nil {
		c.Conn.End()
		c.View.Show()
	}
	return err
}

func (c *DeviceCommands) start(ctx context.Context) error {
	c.sendLocalNetworkDirect()
	return c.Plane.Start(ctx, c.up)
}

func (c *DeviceCommands) up() { c.refused(c.Conn.Started()) }

// TakeMap and Retry leave the status and the kill switch, but one that the map turns on, to
// the loop, which has both follow before it takes anything else.
func (l *LoopCommands) TakeMap(ctx context.Context, envelope []byte) {
	c := (*DeviceCommands)(l)
	before := c.Settings()
	step, taken := c.Take(envelope)
	if !taken {
		return
	}
	after := c.Settings()
	if after.KillSwitch && !before.KillSwitch {
		_ = c.followKillSwitch(ctx, true) // before anything else that the map changes
	}
	c.enterHost(ctx)
	c.Plane.Use(after)
	c.Report.Took(after)
	_ = c.follow(ctx, step) // logged, retried and in the status
}

func (l *LoopCommands) Retry(ctx context.Context) {
	c := (*DeviceCommands)(l)
	_ = c.follow(ctx, c.Conn.RetryDue()) // as above
}

// End is the node stopping, which is no disconnect. The kill switch is narrowed to what it
// lets out while the device is down, so an update that fails to start leaks nothing. It
// has all of within for it, however long the data plane took to stop.
func (l *LoopCommands) End(within time.Duration) {
	c := (*DeviceCommands)(l)
	c.Conn.End()
	c.Plane.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	_ = c.settle(ctx, true)
}

// FollowKillSwitch puts the kill switch as the connection, the choices and the data plane
// have it. The status says if that failed.
func (l *LoopCommands) FollowKillSwitch(ctx context.Context) {
	_ = (*DeviceCommands)(l).followKillSwitch(ctx, false)
}

// enterHost comes before anything is done to the machine: as the node begins, or with the
// first map that doesn't ask a member's machine to serve. The kill switch is narrowed
// first: until then a crashed run's lets out what it let out connected (on macOS DNS to
// the direct upstreams from any socket), and Host.Enter points the system at them.
func (c *DeviceCommands) enterHost(ctx context.Context) {
	if c.Host == nil || c.Member.KeepsHostAsFound() {
		return
	}
	if !c.entered {
		c.entered = true
		_ = c.followKillSwitch(ctx, false)
		c.Host.Enter(c.Conn.State() == domain.ConnectionStarting)
	}
	if !c.Member.Out() {
		c.Host.RunPrograms(ctx)
	}
}

func (c *DeviceCommands) take(ctx context.Context, do func(context.Context) error) (<-chan error, error) {
	done, err := c.Turns.Take(ctx, do)
	if errors.Is(err, ports.ErrNotRunning) {
		err = domain.ErrNotRunning
	}
	return done, err
}

// follow is the one place where the connection's moves reach the data plane.
func (c *DeviceCommands) follow(ctx context.Context, step domain.Step) error {
	switch step {
	case domain.Start:
		err := c.start(ctx)
		if err != nil {
			c.refused(c.Conn.StartFailed())
			if c.Conn.State() != domain.ConnectionRetrying {
				c.RecordTaken()
			}
		}
		if failed := new(ports.StartError); errors.As(err, &failed) {
			return &domain.StartFailedError{Step: failed.Step}
		}
		return err
	case domain.Apply:
		c.Plane.Apply(ctx, netmap.NodeID{})
	case domain.Stop:
		c.Plane.Stop()
	}
	return nil
}

// settle comes before the answer to a request, which carries the status. Its error is the
// kill switch's.
func (c *DeviceCommands) settle(ctx context.Context, due bool) error {
	err := c.followKillSwitch(ctx, due)
	c.View.Show()
	return err
}

// RecordTaken records what a restart in this boot is to come back to.
func (c *DeviceCommands) RecordTaken() {
	c.record(func() bool { c.taken = c.Conn.MeantUp(); return c.taken })
}

// record holds recording over pick too, so the node's choice is read and written in the
// record's order.
func (c *DeviceCommands) record(pick func() bool) {
	if c.Record == nil {
		return
	}
	c.recording.Lock()
	defer c.recording.Unlock()
	connect := pick()
	if err := c.Record.Save(connect); err != nil {
		c.Log.Error("recording the connect request failed: a restart in this boot starts as configured", "connect", connect, "err", err)
	}
}
