package usecases

import (
	"context"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// DeviceCommands is what a device does. Those in connect.go, quit.go and choose.go are the
// member's, for any goroutine; those here are for the one that runs the node.
type DeviceCommands struct {
	MapCommands
	Turns    ports.Turns
	Choices  ports.Choices
	Defaults domain.Choices // config.json's
	// Record is nil where a restart goes by the configuration.
	Record     ports.ConnectRecord
	Plane      ports.DataPlane
	KillSwitch ports.KillSwitch
	Host       ports.Host // nil in a server's worker
	View       ports.View

	// choosing keeps what is checked, stored and shown of the choices in one order.
	choosing sync.Mutex
	// recording is held over the record's writes; taken is the connect choice that the
	// node last took.
	recording sync.Mutex
	taken     bool
	entered   bool
}

// settings are what the device runs with.
func (c *DeviceCommands) settings() domain.Settings {
	return domain.Settle(c.Choices.Get(), c.Defaults)
}

// Begin starts a device that is meant to be up and has a place in its map. Its error ends
// the node: one that can't carry its first map shouldn't look up. Any later start that
// fails is tried again.
func (c *DeviceCommands) Begin(ctx context.Context) error {
	c.enterHost(ctx)
	if c.Conn.State() != domain.ConnectionStarting {
		return nil
	}
	err := c.Plane.Start(ctx, c.up)
	if err != nil {
		c.Conn.End()
		c.View.Show()
	}
	return err
}

func (c *DeviceCommands) up() { c.refused(c.Conn.Started()) }

// TakeMap and Retry leave the kill switch and the status to the loop, which has both follow
// before it takes anything else.
func (c *DeviceCommands) TakeMap(ctx context.Context, envelope []byte) {
	if step, taken := c.Take(envelope); taken {
		c.enterHost(ctx)
		_ = c.follow(ctx, step) // logged, retried and in the status
	}
}

func (c *DeviceCommands) Retry(ctx context.Context) {
	_ = c.follow(ctx, c.Conn.RetryDue()) // as above
}

// End is the node stopping, which is no disconnect. The kill switch is narrowed to what it
// lets out while the device is down, so an update that fails to start leaks nothing. It
// has all of within for it, however long the data plane took to stop.
func (c *DeviceCommands) End(within time.Duration) {
	c.Conn.End()
	c.Plane.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	_ = c.settle(ctx, true)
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
		_ = c.KillSwitch.Follow(ctx, false)
		c.Host.Enter(c.Conn.State() == domain.ConnectionStarting)
	}
	if !c.Member.Out() {
		c.Host.RunPrograms(ctx)
	}
}

// follow is the one place where the connection's moves reach the data plane.
func (c *DeviceCommands) follow(ctx context.Context, step domain.Step) error {
	switch step {
	case domain.Start:
		err := c.Plane.Start(ctx, c.up)
		if err != nil {
			c.refused(c.Conn.StartFailed())
			if c.Conn.State() != domain.ConnectionRetrying {
				c.RecordTaken()
			}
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
	err := c.KillSwitch.Follow(ctx, due)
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
