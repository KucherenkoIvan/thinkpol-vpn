package domain

import (
	"cmp"
	"slices"

	"github.com/KucherenkoIvan/go-kernel/ddd"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Plugin is what a plugin says it is.
type Plugin struct{ Name, Version string }

// PluginNameError: no plugin can be the transport Name.
type PluginNameError struct {
	ddd.DomainError
	Name string
	// BuiltIn: thinkpol has a transport of that name itself.
	BuiltIn bool
}

func (e *PluginNameError) Error() string { return "plugin_name" }

func (e *PluginNameError) ErrorDetails() map[string]string { return map[string]string{"name": e.Name} }

// InstalledAs is the transport that the plugin becomes: name, or if that is empty what it
// calls itself. builtIn are thinkpol's own transports.
func (p Plugin) InstalledAs(name string, builtIn []string) (string, error) {
	name = cmp.Or(name, p.Name)
	own := slices.Contains(builtIn, name)
	if own || netmap.CheckTransport(name) != nil {
		return "", &PluginNameError{Name: name, BuiltIn: own}
	}
	return name, nil
}
