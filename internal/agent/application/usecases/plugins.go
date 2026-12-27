package usecases

import (
	"context"
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// PluginCommands installs plugins and names them in config.json. A running node takes
// neither before its next start.
type PluginCommands struct {
	Programs ports.PluginGateway
	Config   ports.PluginConfig
	BuiltIn  []string // thinkpol's own transports
}

// Add installs the program at file, once it ran and said what it is, as the transport
// name, or if that is empty as what it calls itself, in place of the one before.
// options nil keeps the transport's. Whatever stops it leaves the config with a program
// that is there: the new one is moved into place before the config names it.
func (c *PluginCommands) Add(ctx context.Context, file, name string, options []byte) (as string, about domain.Plugin, err error) {
	release, err := c.Programs.Hold()
	if err != nil {
		return "", about, err
	}
	defer release()
	if options != nil {
		if err := c.Config.CheckOptions(options); err != nil {
			return "", about, fmt.Errorf("the options: %w", err)
		}
	}
	if about, err = c.Programs.Try(ctx, file); err != nil {
		return "", about, err
	}
	if as, err = about.InstalledAs(name, c.BuiltIn); err != nil {
		return as, about, err
	}
	save, err := c.Config.Naming(as, c.Programs.Path(as), options)
	if err != nil {
		return "", about, fmt.Errorf("not installed: %w", err)
	}
	if err := c.Programs.Install(as); err != nil {
		return "", about, err
	}
	if err := save(); err != nil {
		return "", about, fmt.Errorf("the program is in place, but the config isn't changed (add it again): %w", err)
	}
	return as, about, nil
}

// Remove takes the transport name out of the config, and then its program away. ask comes
// before anything is changed, and its error leaves all as it is.
func (c *PluginCommands) Remove(name string, ask func() error) error {
	release, err := c.Programs.Hold()
	if err != nil {
		return err
	}
	defer release()
	installed, err := c.Config.Programs()
	if err != nil {
		return err
	}
	path, ok := installed[name]
	if !ok {
		return domain.ErrNoPlugin
	}
	if err := ask(); err != nil {
		return err
	}
	save, err := c.Config.Without(name)
	if err != nil {
		return err
	}
	if err := save(); err != nil {
		return err
	}
	return c.Programs.Remove(path)
}
