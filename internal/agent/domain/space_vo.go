package domain

import (
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Space is one that the machine is in.
type Space struct {
	ID netmap.SpaceID
	// Node is what the machine is there.
	Node netmap.NodeID
	// Active: the machine runs it.
	Active bool
	// Name is empty where the map gives none.
	Name string
	Mode Mode
	// Unreadable: its files don't read, so nothing but the id is known.
	Unreadable bool
}

// Spaces are those the machine is in.
type Spaces []Space

// Find is nil for a space the machine isn't in.
func (s Spaces) Find(id netmap.SpaceID) *Space {
	if i := slices.IndexFunc(s, func(o Space) bool { return o.ID == id }); i >= 0 {
		return &s[i]
	}
	return nil
}
