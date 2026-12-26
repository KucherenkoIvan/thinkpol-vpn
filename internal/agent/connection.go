package agent

import (
	"errors"
	"fmt"
	"log/slog"
)

// Tunnel is what the node's own side does; whether anything answers is Reach's.
type Tunnel uint8

const (
	// A device's data plane is down on purpose (the space's maps are still
	// followed), or the node isn't running.
	TunnelStopped Tunnel = iota
	// Meant to be up and not up yet.
	TunnelStarting
	// A device's data plane is up.
	TunnelRunning
	// Meant to be up, but the map has no section for the node, or
	// (Status.ModeMismatch) one its mode doesn't run; it starts once a map has a
	// place for it again.
	TunnelRemoved
	// Meant to be up, but a device's start failed, or a server serves none of
	// its map's listeners after trying. It starts again when the retry is due, a
	// newer map comes or a Connect asks.
	TunnelRetrying
	// A running server whose first serve of its map has ended with at least
	// one listener serving, or with none listed. A listener serves once each
	// space's worker knows it, or after the supervisor's StopTimeout.
	TunnelServing
)

func (t Tunnel) String() string {
	switch t {
	case TunnelStopped:
		return "stopped"
	case TunnelStarting:
		return "starting"
	case TunnelRunning:
		return "running"
	case TunnelRemoved:
		return "removed"
	case TunnelRetrying:
		return "retrying"
	case TunnelServing:
		return "serving"
	}
	return "unknown"
}

// errInvalidTransition is a bug in what drives the connection.
var errInvalidTransition = errors.New("agent: invalid connection transition")

// connection moves only through its methods: each refuses a move its state
// can't make and leaves it where it was.
type connection struct {
	state   Tunnel
	refused int
}

// newConnection's removed: the node's map has no section for it.
func newConnection(connect, removed bool) connection {
	switch {
	case !connect:
		return connection{state: TunnelStopped}
	case removed:
		return connection{state: TunnelRemoved}
	}
	return connection{state: TunnelStarting}
}

func (c *connection) refuse(move string) error {
	c.refused++
	return fmt.Errorf("%w: %s while %s", errInvalidTransition, move, c.state)
}

func (c *connection) stopped() bool { return c.state == TunnelStopped }

// connect is a Connect while the data plane isn't up. inSpace is false when the
// map doesn't have the node.
func (c *connection) connect(inSpace bool) error {
	switch {
	case c.state == TunnelStopped && !inSpace:
		c.state = TunnelRemoved
	case c.state == TunnelStopped, c.state == TunnelRetrying && inSpace:
		c.state = TunnelStarting
	default:
		return c.refuse("connect")
	}
	return nil
}

// resume is a start nobody asked for, or, from running, of a data plane that comes
// back with another route scope.
func (c *connection) resume() error {
	switch c.state {
	case TunnelRemoved, TunnelRetrying, TunnelRunning:
		c.state = TunnelStarting
		return nil
	}
	return c.refuse("resume")
}

func (c *connection) started() error {
	if c.state != TunnelStarting {
		return c.refuse("started")
	}
	c.state = TunnelRunning
	return nil
}

// startFailed without retry leaves the connection down: a Connect from
// disconnected, or the node's first start, reports the error itself.
func (c *connection) startFailed(retry bool) error {
	if c.state != TunnelStarting {
		return c.refuse("start failed")
	}
	c.state = TunnelStopped
	if retry {
		c.state = TunnelRetrying
	}
	return nil
}

func (c *connection) disconnect() error {
	switch c.state {
	case TunnelRunning, TunnelRemoved, TunnelRetrying:
		c.state = TunnelStopped
		return nil
	}
	return c.refuse("disconnect")
}

func (c *connection) remove() error {
	switch c.state {
	case TunnelRunning, TunnelRetrying:
		c.state = TunnelRemoved
	case TunnelRemoved, TunnelStopped:
	default:
		return c.refuse("remove")
	}
	return nil
}

func logRefused(log *slog.Logger, err error) {
	if err != nil {
		log.Error("connection", "err", err)
	}
}
