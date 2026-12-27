package ports

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// PluginGateway keeps the plugins' programs where nobody but the machine's administrator
// can change them.
type PluginGateway interface {
	// Hold comes first, and keeps everybody else out until release, which drops a program
	// that was tried and not installed.
	Hold() (release func(), err error)
	// Try takes a copy of the program at file and runs the copy until it has said what it
	// is. The file may change any time; the copy can't.
	Try(ctx context.Context, file string) (domain.Plugin, error)
	// Path is where Install puts the program of the transport name.
	Path(name string) string
	// Install puts the copy that Try ran there, in place of the program before.
	Install(name string) error
	// Remove takes the program at path away, unless it was installed by hand.
	Remove(path string) error
}

// PluginConfig is config.json's word on plugins.
type PluginConfig interface {
	// Programs are the plugins' paths by their transports' names; none without a config.json.
	Programs() (map[string]string, error)
	CheckOptions(options []byte) error
	// Naming and Without write nothing before save. An error means that a node wouldn't
	// start with the change. options nil keeps those that are there.
	Naming(name, path string, options []byte) (save func() error, err error)
	Without(name string) (save func() error, err error)
}
