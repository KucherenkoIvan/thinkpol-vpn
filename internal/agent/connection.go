package agent

import (
	"errors"
	"fmt"
	"log/slog"
)

type connState uint8

const (
	// Down on purpose; the space's maps are still followed.
	connDisconnected connState = iota
	// Meant to be up, its data plane starting.
	connConnecting
	connConnected
	// Meant to be up, but the map has no section for the node; it starts
	// once a map has one again.
	connRemoved
	// Meant to be up, but its start failed; it starts again when the retry is
	// due, a newer map comes or a Connect asks.
	connRetrying
)

func (s connState) String() string {
	switch s {
	case connDisconnected:
		return "disconnected"
	case connConnecting:
		return "connecting"
	case connConnected:
		return "connected"
	case connRemoved:
		return "removed"
	case connRetrying:
		return "retrying"
	}
	return "unknown"
}

// errInvalidTransition is a bug in what drives the connection.
var errInvalidTransition = errors.New("agent: invalid connection transition")

// connection moves only through its methods: each refuses a move its state
// can't make and leaves it where it was.
type connection struct {
	state   connState
	refused int
}

// newConnection's removed: the node's map has no section for it.
func newConnection(connect, removed bool) connection {
	switch {
	case !connect:
		return connection{state: connDisconnected}
	case removed:
		return connection{state: connRemoved}
	}
	return connection{state: connConnecting}
}

func (c *connection) refuse(move string) error {
	c.refused++
	return fmt.Errorf("%w: %s while %s", errInvalidTransition, move, c.state)
}

func (c *connection) disconnected() bool { return c.state == connDisconnected }

// connect is a Connect while the data plane isn't up. inSpace is false when the
// map doesn't have the node.
func (c *connection) connect(inSpace bool) error {
	switch {
	case c.state == connDisconnected && !inSpace:
		c.state = connRemoved
	case c.state == connDisconnected, c.state == connRetrying && inSpace:
		c.state = connConnecting
	default:
		return c.refuse("connect")
	}
	return nil
}

func (c *connection) resume() error {
	switch c.state {
	case connRemoved, connRetrying:
		c.state = connConnecting
		return nil
	}
	return c.refuse("resume")
}

func (c *connection) started() error {
	if c.state != connConnecting {
		return c.refuse("started")
	}
	c.state = connConnected
	return nil
}

// startFailed without retry leaves the connection down: a Connect from
// disconnected, or the node's first start, reports the error itself.
func (c *connection) startFailed(retry bool) error {
	if c.state != connConnecting {
		return c.refuse("start failed")
	}
	c.state = connDisconnected
	if retry {
		c.state = connRetrying
	}
	return nil
}

func (c *connection) disconnect() error {
	switch c.state {
	case connConnected, connRemoved, connRetrying:
		c.state = connDisconnected
		return nil
	}
	return c.refuse("disconnect")
}

func (c *connection) remove() error {
	switch c.state {
	case connConnected, connRetrying:
		c.state = connRemoved
	case connRemoved, connDisconnected:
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
