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
