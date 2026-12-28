package domain

import "github.com/KucherenkoIvan/thinkpol-vpn/netmap"

// Space is one that the machine is in, or may be.
type Space struct {
	ID netmap.SpaceID
	// Active: the machine runs it.
	Active bool
	// Name is the map's, or the approval's until there is one; empty where neither gives it.
	Name string
	// Mode is empty for one that is SpaceUnreadable.
	Mode  Mode
	State SpaceState
}

type SpaceState uint8

const (
	// SpaceMember: the machine is its node.
	SpaceMember SpaceState = iota + 1
	// SpaceApproved: the admin let the machine in, and it has no map yet.
	SpaceApproved
	// SpaceUnreadable: its files don't read.
	SpaceUnreadable
)
