// Package ports are what the agent's use cases need of everything else.
package ports

import (
	"context"
	"errors"
	"net/netip"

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

// ErrNotRunning: the node has ended.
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
	// resolvers follow it. Its error, a *StartError, leaves nothing of the data plane.
	Start(ctx context.Context, up func()) error
	// Apply puts the newest map in force, and tries again itself if that fails. picked
	// is the entry node whose transports were just picked, if any.
	Apply(ctx context.Context, picked netmap.NodeID)
	// LayOut puts the rules in force. Its error is rules.ErrSplitTunnelUnavailable for a
	// split tunnel in force failing closed, or ErrSplitTunnelIncomplete, or the router
	// keeps the rules it had.
	LayOut() error
	// SendDirect has the local network go around the tunnel, whatever the rules say.
	SendDirect(localNetwork []netip.Prefix)
	Stop()
	// Rest has it send as little as it can while the machine rests, over a new Start too.
	// suspended is closed once no link is open that may be closed, or it rests no more.
	Rest(resting bool) (suspended <-chan struct{})
	// Moved has it open its links anew at once, or as soon as there is a network.
	Moved(online bool)
	// Refresh has it ask how each link is now. known is closed once each has answered or
	// failed, or some seconds later.
	Refresh() (known <-chan struct{})
	// Entries are the addresses at which it may dial its entry nodes, on Apply's map.
	// routed is whether the OS sends it traffic now.
	Entries() (entries []netip.AddrPort, routed bool)
	// Names is how names resolve now.
	Names() Names
}

// StartError is a data plane that failed to start. Step is safe to show anyone; Err is the
// detail, for the node's own log.
type StartError struct {
	Step string
	Err  error
}

func (e *StartError) Error() string { return e.Err.Error() }
func (e *StartError) Unwrap() error { return e.Err }

// ErrSplitTunnelIncomplete: the router enforces the rules, but the rest of the layout
// failed.
var ErrSplitTunnelIncomplete = errors.New("agent: split tunnel enforced, but laying out the rest of it failed")

// Names is how a connected device's OS resolves names.
type Names struct {
	// Unprotected: maybe outside the node's resolver (pointing it failed, or another
	// link's domains in systemd-resolved), so names may leave outside the tunnel.
	Unprotected bool
	// Causes are for people, and name no server address, only a service or link and match
	// domains.
	Causes []string
	// SpaceUnresolved: in mode lan the OS couldn't be given the node's resolver for the
	// space's names, or ignores it (Windows, under Group Policy's own name rules).
	SpaceUnresolved bool
	// UpstreamsStale: the last read of the OS's own resolvers failed, so the direct
	// upstreams are the ones read before and `direct` names may not resolve. The OS still
	// resolves through the node: on its own it is not Unprotected.
	UpstreamsStale bool
	// NoUpstream: the resolver has no direct upstream to ask, or the OS names none now
	// (its previous ones are still asked): `direct` names may not resolve. Not set with
	// UpstreamsStale: those upstreams are unknown, not absent.
	NoUpstream bool
}

// KillSwitch is the host's. What was put in place stays when the process ends.
type KillSwitch interface {
	// Hold has nothing leave but l. due: also if it was only just put so. The error of one
	// that isn't in place, or not whole, may be ErrKillSwitchUnsupported.
	Hold(ctx context.Context, l domain.MayLeave, due bool) error
	// Remove takes away what any run left.
	Remove() error
}

var ErrKillSwitchUnsupported = errors.New("agent: the host has no kill switch")

// Host is the machine.
type Host interface {
	// Enter puts back what an earlier run left on it. connecting: the data plane starts
	// next, and takes the routing over anyway.
	Enter(connecting bool)
	// RunPrograms starts the programs of transports, if they don't run yet: not before a
	// map has a place for the node, as the kill switch lets them out.
	RunPrograms(ctx context.Context)
	// Subnets are the networks it is on.
	Subnets() []netip.Prefix
	// Clean takes away everything of the node that is on it. left is what it couldn't, by
	// name.
	Clean() (left []string)
}

// Report is what the status says of the choices and of maps. Any goroutine may call it.
type Report interface {
	// Chose shows what is chosen, before the data plane is given it; Took once it was.
	Chose(own domain.Choices, s domain.Settings)
	Took(s domain.Settings)
	MapRefused()
	KillSwitch(domain.KillSwitchStatus)
}

// View shows where the node stands now, and tells what has just happened.
type View interface{ Show() }
