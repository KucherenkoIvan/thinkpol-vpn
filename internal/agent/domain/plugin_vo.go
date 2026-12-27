package domain

import (
	"cmp"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Plugin is what a plugin says it is.
type Plugin struct{ Name, Version string }

// InstalledAs is the transport that the plugin becomes, refused or not: name, or if that
// is empty what it calls itself. builtIn are thinkpol's own transports.
func (p Plugin) InstalledAs(name string, builtIn []string) (string, error) {
	name = cmp.Or(name, p.Name)
	if slices.Contains(builtIn, name) {
		return name, ErrBuiltInTransport
	}
	if netmap.CheckTransport(name) != nil {
		return name, ErrBadTransportName
	}
	return name, nil
}
