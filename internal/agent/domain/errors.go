package domain

import (
	"strings"

	"github.com/KucherenkoIvan/go-kernel/ddd"
)

// InvalidMoveError is a bug in what drives the connection.
type InvalidMoveError struct {
	ddd.DomainError
	Move  string
	State ConnectionState
}

func (e *InvalidMoveError) Error() string { return "connection_invalid_move" }

func (e *InvalidMoveError) ErrorDetails() map[string]string {
	return map[string]string{"move": e.Move, "state": e.State.String()}
}

// OtherNodesSectionError: the section that the node's key opens is another node's.
type OtherNodesSectionError struct {
	ddd.DomainError
	Section, Node string
}

func (e *OtherNodesSectionError) Error() string { return "other_nodes_section" }

func (e *OtherNodesSectionError) ErrorDetails() map[string]string {
	return map[string]string{"section": e.Section, "node": e.Node}
}

// StartFailedError: the data plane didn't start. What failed at the step is for the node's
// own log.
type StartFailedError struct {
	ddd.DomainError
	Step string
}

func (e *StartFailedError) Error() string { return "start_failed" }

func (e *StartFailedError) ErrorDetails() map[string]string { return map[string]string{"step": e.Step} }

// DNSUnprotectedError: the device is up, but its OS may resolve names outside the tunnel.
// The causes are for people.
type DNSUnprotectedError struct {
	ddd.DomainError
	Causes []string
}

func (e *DNSUnprotectedError) Error() string { return "dns_not_protected" }

func (e *DNSUnprotectedError) ErrorDetails() map[string]string {
	// They hold names that the OS was given, in any bytes.
	return map[string]string{"causes": strings.ToValidUTF8(strings.Join(e.Causes, "; "), "\uFFFD")}
}

// KillSwitchNotEnforcedError: what was chosen is stored and acted on, but the kill switch
// isn't as meant, and the node tries again.
type KillSwitchNotEnforcedError struct {
	ddd.DomainError
	Reason KillSwitchError
}

func (e *KillSwitchNotEnforcedError) Error() string { return "kill_switch_not_enforced" }

func (e *KillSwitchNotEnforcedError) ErrorDetails() map[string]string {
	return map[string]string{"reason": string(e.Reason)}
}

// HostNotRestoredError has what of the node is left on the host, by name.
type HostNotRestoredError struct {
	ddd.DomainError
	Left []string
}

func (e *HostNotRestoredError) Error() string { return "host_not_restored" }

func (e *HostNotRestoredError) ErrorDetails() map[string]string {
	return map[string]string{"left": strings.Join(e.Left, ", ")}
}

// RefusedError is what a member can't have, or not as asked, with nothing to say but why.
type RefusedError struct {
	ddd.DomainError
	code string
}

func (e *RefusedError) Error() string { return e.code }

// InSpaceAlreadyError is ErrAlreadyInSpace for a join link, with the space that it is to.
type InSpaceAlreadyError struct {
	ddd.DomainError
	Space
}

func (e *InSpaceAlreadyError) Error() string { return ErrAlreadyInSpace.Error() }
func (e *InSpaceAlreadyError) Unwrap() error { return ErrAlreadyInSpace }

func (e *InSpaceAlreadyError) ErrorDetails() map[string]string {
	return map[string]string{"space": e.ID.String(), "name": e.Name}
}

var (
	// ErrClosedOff: a server always serves its space, and has nothing for a member to choose.
	ErrClosedOff = &RefusedError{code: "closed_off"}
	// ErrNoSpace: the machine is in no space yet.
	ErrNoSpace = &RefusedError{code: "no_space"}
	// ErrUnknownSpace: the machine has no such space.
	ErrUnknownSpace = &RefusedError{code: "unknown_space"}
	// ErrSpaceUnreadable: the files of the space don't read.
	ErrSpaceUnreadable = &RefusedError{code: "space_unreadable"}
	// ErrFilesElsewhere: the service was started so that it couldn't go on without its space.
	ErrFilesElsewhere = &RefusedError{code: "files_elsewhere"}
	// ErrNotRunning: the node has ended. What was chosen is stored for its next start.
	ErrNotRunning = &RefusedError{code: "not_running"}

	ErrUnknownSplitTunnel = &RefusedError{code: "unknown_split_tunnel"}
	// ErrSplitTunnelUnavailable: the space's map can't build it (no chain, or no domestic
	// list). It is kept, and enforced failing closed.
	ErrSplitTunnelUnavailable = &RefusedError{code: "split_tunnel_unavailable"}
	// ErrSplitTunnelNotEnforced is a choice whose layout failed before the router took it:
	// the router keeps the one it had until a retry lays the new one out.
	ErrSplitTunnelNotEnforced = &RefusedError{code: "split_tunnel_not_enforced"}
	// ErrSplitTunnelIncomplete is a choice the router enforces, the rest of whose layout (an
	// exit node's device, the OS routing table) failed and is retried.
	ErrSplitTunnelIncomplete = &RefusedError{code: "split_tunnel_incomplete"}

	// ErrNamesUnsupported: this node's system can't route by a site's name.
	ErrNamesUnsupported = &RefusedError{code: "names_unsupported"}
	// ErrAppsUnsupported: only a phone can have some of its apps outside the tunnel.
	ErrAppsUnsupported = &RefusedError{code: "apps_unsupported"}
	ErrBadApp          = &RefusedError{code: "bad_app"}

	ErrUnknownMode = &RefusedError{code: "unknown_mode"}
	// ErrNoExit: the space sends the device's internet traffic nowhere, so there is
	// nothing to take all of it to.
	ErrNoExit           = &RefusedError{code: "no_exit"}
	ErrUnknownExit      = &RefusedError{code: "unknown_exit"}
	ErrUnknownNode      = &RefusedError{code: "unknown_node"}
	ErrUnknownTransport = &RefusedError{code: "unknown_transport"}
	// ErrFallbackOnly is a transport the space keeps for when the others fail.
	ErrFallbackOnly = &RefusedError{code: "fallback_only"}

	ErrNoPlugin         = &RefusedError{code: "no_plugin"}
	ErrBadTransportName = &RefusedError{code: "bad_transport_name"}
	// ErrBuiltInTransport: a plugin can't take the place of a transport of thinkpol's own.
	ErrBuiltInTransport = &RefusedError{code: "built_in_transport"}

	ErrNotJoining     = &RefusedError{code: "not_joining"}
	ErrAlreadyInSpace = &RefusedError{code: "already_in_space"}
	ErrBadLink        = &RefusedError{code: "bad_link"}
	ErrNothingAsked   = &RefusedError{code: "nothing_asked"} // neither LAN nor tunnel
	ErrBadJoinName    = &RefusedError{code: "bad_name"}
	// ErrConfigDiffers: config.json lacks the link's transport.
	ErrConfigDiffers = &RefusedError{code: "config_differs"}

	// ErrMapRefused is a map the node can't use, whoever handed it over.
	ErrMapRefused = &RefusedError{code: "map_refused"}
	// ErrSpaceNotActive is a map of a space that the machine is in and doesn't run now.
	ErrSpaceNotActive = &RefusedError{code: "space_not_active"}
	// ErrMapNotNewer: an older map than the node's, or another of its version.
	ErrMapNotNewer = &RefusedError{code: "map_not_newer"}
)
