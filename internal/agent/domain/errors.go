package domain

import "github.com/KucherenkoIvan/go-kernel/ddd"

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

// RefusedError is a choice, a join or a plugin that isn't to be had, with nothing to say but which
// rule refuses it.
type RefusedError struct {
	ddd.DomainError
	code string
}

func (e *RefusedError) Error() string { return e.code }

var (
	// ErrClosedOff: a server always serves its space, and has nothing for a member to choose.
	ErrClosedOff          = &RefusedError{code: "closed_off"}
	ErrUnknownSplitTunnel = &RefusedError{code: "unknown_split_tunnel"}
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
	ErrBadJoinName    = &RefusedError{code: "bad_join_name"}
	// ErrConfigDiffers: config.json lacks the link's transport.
	ErrConfigDiffers = &RefusedError{code: "config_differs"}

	// ErrMapRefused is a map the node can't use, whoever handed it over.
	ErrMapRefused = &RefusedError{code: "map_refused"}
)
