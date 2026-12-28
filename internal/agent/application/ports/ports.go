// Package ports are what the agent's use cases need of everything else.
package ports

import (
	"context"
	"errors"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Choices keeps what the member chose. Change stores the ones in change beside the
// others, or changes nothing.
type Choices interface {
	Get() domain.Choices
	Change(change domain.Choices) error
}

// ConnectRecord keeps a device's connect choice for the boot it was made in, so a
// restart (a crash, an update) comes back as the member left it. Load's ok
// is false with none for this boot.
type ConnectRecord interface {
	Load() (connect, ok bool, err error)
	Save(connect bool) error
}

// ErrNotRunning: the node has ended. What was chosen is stored for its next start.
var ErrNotRunning = errors.New("agent: the node is not running")

// Turns has the node do one thing at a time, on the goroutine that runs it.
type Turns interface {
	// Take returns once it is do's turn, and do's outcome comes on the channel. An
	// error (ErrNotRunning, or ctx's) means do never runs. do gets the node's context.
	Take(ctx context.Context, do func(ctx context.Context) error) (<-chan error, error)
	// Ended returns once the node has ended.
	Ended()
}

// DataPlane is a device's. Apply, LayOut and Stop have nothing to do to one that is
// down, but that Stop clears what a crashed run left.
type DataPlane interface {
	// Use has it go by s from then on; Apply, LayOut or a new Start puts it in force.
	Use(s domain.Settings)
	// Start calls up once the tunnel runs, before the kill switch and the system's
	// resolvers follow it. Its error leaves nothing of the data plane.
	Start(ctx context.Context, up func()) error
	// Apply puts the newest map in force, and tries again itself if that fails. picked
	// is the entry node whose transports were just picked, if any.
	Apply(ctx context.Context, picked netmap.NodeID)
	// LayOut puts the rules in force.
	LayOut() error
	Stop()
	// Unprotected is why the system may resolve names outside the tunnel, nil if it
	// doesn't.
	Unprotected() error
}

// KillSwitch is the host's.
type KillSwitch interface {
	// Follow puts it as the connection, the choices and the data plane have it. due:
	// also if it was only just put so. An error is one it tries again after.
	Follow(ctx context.Context, due bool) error
	// Drop removes it, whatever holds it.
	Drop(ctx context.Context) error
}

// Host is the machine.
type Host interface {
	// Enter puts back what an earlier run left on it. connecting: the data plane starts
	// next, and takes the routing over anyway.
	Enter(connecting bool)
	// RunPrograms starts the programs of transports, if they don't run yet: not before a
	// map has a place for the node, as the kill switch lets them out.
	RunPrograms(ctx context.Context)
	// Leave takes away everything of the node that is on it.
	Leave() error
}

// Report is what the status says of the choices and of maps. Any goroutine may call it.
type Report interface {
	// Chose shows what is chosen, before the data plane is given it; Took once it was.
	Chose(own domain.Choices, s domain.Settings)
	Took(s domain.Settings)
	MapRefused()
}

// View shows where the node stands now, and tells what has just happened.
type View interface{ Show() }
