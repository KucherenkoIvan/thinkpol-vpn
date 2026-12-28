package domain

import "github.com/KucherenkoIvan/thinkpol-vpn/netmap"

// Space is one that the machine is in.
type Space struct {
	ID netmap.SpaceID
	// Active: the machine runs it.
	Active bool
	// Name is empty where the map gives none.
	Name string
	Mode Mode
	// Unreadable: its files don't read, so nothing but the id is known.
	Unreadable bool
}
