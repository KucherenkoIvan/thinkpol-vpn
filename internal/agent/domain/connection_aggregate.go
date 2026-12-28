package domain

import (
	"github.com/KucherenkoIvan/go-kernel/ddd"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// ConnectionState is what the node's own side does; whether anything answers is
// not its.
type ConnectionState uint8

const (
	// Down on purpose (the space's maps are still followed), or the node isn't
	// running.
	ConnectionStopped ConnectionState = iota
	// Meant to be up and not up yet.
	ConnectionStarting
	// A device's data plane is up.
	ConnectionRunning
	// Meant to be up, but the node runs nothing of its map (Membership.Out); it
	// starts once a map has a place for it again.
	ConnectionRemoved
	// Meant to be up, but its start failed, or a closed off node serves none of its
	// map's listeners after trying. It starts again when the retry is due, on a
	// newer map or on a Connect.
	ConnectionRetrying
	// A closed off node serves its map: at least one listener, or none is listed.
	ConnectionServing
)

func (s ConnectionState) String() string {
	switch s {
	case ConnectionStopped:
		return "stopped"
	case ConnectionStarting:
		return "starting"
	case ConnectionRunning:
		return "running"
	case ConnectionRemoved:
		return "removed"
	case ConnectionRetrying:
		return "retrying"
	case ConnectionServing:
		return "serving"
	}
	return "unknown"
}

// Step is what a move of the connection asks of the data plane.
type Step uint8

const (
	Stay Step = iota
	Start
	// Apply the map to the data plane that is up.
	Apply
	Stop
)

// Connection is a node's connection to its space. A method that its state can't make
// is an InvalidMoveError, a bug in the caller, and leaves it where it was.
type Connection struct {
	ddd.EventRecorder[Event]
	state   ConnectionState
	meantUp bool
	// retried: a start that fails now is tried again.
	retried bool
	// changing: the data plane goes down and comes back in another mode.
	changing bool
	// left goes with quit.
	quit, left bool
	// next is the space that the machine goes on in once the node has ended, zero for none;
	// nil while it stays in this one.
	next    *netmap.SpaceID
	refused int
}

// NewConnection starts a node; out is Membership.Out.
func NewConnection(connect, out bool) *Connection {
	c := &Connection{meantUp: connect}
	switch {
	case connect && out:
		c.state = ConnectionRemoved
	case connect:
		c.state = ConnectionStarting
	}
	return c
}

// StartsConnected is whether a start under the service connects: a later one in the
// same boot does as the boot's record says, so that neither a crash nor an update
// undoes what the member chose.
func StartsConnected(recorded *bool, onBoot bool) bool {
	if recorded != nil {
		return *recorded
	}
	return onBoot
}

func (c *Connection) State() ConnectionState { return c.state }

// MeantUp is what a restart in this boot comes back to. The node's own end leaves
// it: a stop is not a disconnect.
func (c *Connection) MeantUp() bool { return c.meantUp }

// HasQuit is so after a Leave too.
func (c *Connection) HasQuit() bool { return c.quit }

func (c *Connection) HasLeft() bool { return c.left }

// GoOnIn has the node end for another space, zero for none. It is a stop and no quit: the
// kill switch holds, and the member's connect choice stands.
func (c *Connection) GoOnIn(space netmap.SpaceID) { c.next = &space }

// Next is GoOnIn's space, nil without one.
func (c *Connection) Next() *netmap.SpaceID { return c.next }

// Over is whether the member had the node end.
func (c *Connection) Over() bool { return c.quit || c.next != nil }

// Refused counts the moves refused.
func (c *Connection) Refused() int { return c.refused }

func (c *Connection) refuse(move string) error {
	c.refused++
	return &InvalidMoveError{Move: move, State: c.state}
}

// Connect starts what is down or waits for a retry; a start that fails is tried again
// only in the second case.
func (c *Connection) Connect(out bool) (Step, error) {
	switch c.state {
	case ConnectionRunning, ConnectionRemoved:
		return Stay, nil
	case ConnectionStopped, ConnectionRetrying:
	default:
		return Stay, c.refuse("connect")
	}
	c.meantUp = true
	if out {
		c.state = ConnectionRemoved
		return Stay, nil
	}
	return c.start(c.state == ConnectionRetrying), nil
}

func (c *Connection) start(retried bool) Step {
	c.state, c.retried = ConnectionStarting, retried
	return Start
}

func (c *Connection) Disconnect() (Step, error) {
	switch c.state {
	case ConnectionStopped:
		return Stay, nil
	case ConnectionRunning, ConnectionRemoved, ConnectionRetrying:
		c.state, c.meantUp = ConnectionStopped, false
		return Stop, nil
	}
	return Stay, c.refuse("disconnect")
}

// MapTaken follows a newer map. One that the node runs nothing of always stops the
// data plane, and what a crashed run left if there is none.
func (c *Connection) MapTaken(out bool) (Step, error) {
	if out {
		c.changing = false
		if c.state != ConnectionStopped {
			c.state = ConnectionRemoved
		}
		return Stop, nil
	}
	switch c.state {
	case ConnectionStopped:
		return Stay, nil
	case ConnectionRunning, ConnectionServing:
		return Apply, nil
	case ConnectionRemoved, ConnectionRetrying:
		return c.start(true), nil
	}
	return Stay, c.refuse("take a map")
}

// RetryDue: a start or an Apply failed a while ago.
func (c *Connection) RetryDue() Step {
	switch c.state {
	case ConnectionRetrying:
		return c.start(true)
	case ConnectionRunning:
		return Apply
	}
	return Stay
}

// ModeChanged brings a data plane that is up, or tries to be, back in the new mode.
// Until it came back the kill switch holds, whatever its settings: with the tunnel's
// routes gone, traffic for the space's nodes too would leave in the clear.
func (c *Connection) ModeChanged() Step {
	if c.state != ConnectionRunning && c.state != ConnectionRetrying {
		return Stay
	}
	c.changing = true
	return c.start(true)
}

func (c *Connection) Started() error {
	if c.state != ConnectionStarting {
		return c.refuse("started")
	}
	c.state, c.changing = ConnectionRunning, false
	c.PushEvent(Connected)
	return nil
}

func (c *Connection) StartFailed() error {
	if c.state != ConnectionStarting {
		return c.refuse("start failed")
	}
	c.state, c.meantUp, c.changing = ConnectionStopped, c.retried, false
	if c.retried {
		c.state = ConnectionRetrying
	}
	return nil
}

// Served ends a closed off node's try to serve its map.
func (c *Connection) Served(serving bool) error {
	switch c.state {
	case ConnectionRemoved: // served nothing, as it should
	case ConnectionStarting, ConnectionServing, ConnectionRetrying:
		c.state = ConnectionRetrying
		if serving {
			c.state = ConnectionServing
		}
	default:
		return c.refuse("served")
	}
	return nil
}

// End is the node stopping, or failing its first start.
func (c *Connection) End() { c.state = ConnectionStopped }

// Quit is the last step of the member's quit, after the disconnect: nothing of the
// node is on the host, and its kill switch doesn't come back.
func (c *Connection) Quit() error {
	if c.state != ConnectionStopped {
		return c.refuse("quit")
	}
	c.quit = true
	return nil
}

// Leave is a Quit of a machine that is in no space any more.
func (c *Connection) Leave() error {
	err := c.Quit()
	c.left = err == nil
	return err
}
