package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/transportplugin"
)

const howToRestart = "`systemctl restart thinkpol`, or restart its container"

func init() {
	register(command{
		path:    "plugin add",
		args:    "[-name name] [-options file] <program>",
		summary: "install a transport plugin's program, or a newer one, after starting it once to see what it is; as root",
		run:     runPluginAdd,
	})
}

func runPluginAdd(ctx context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("plugin add", flag.ContinueOnError)
	name := fs.String("name", "", "the transport's name in the map and the config; left out: what the plugin calls itself")
	optionsFile := fs.String("options", "", "a file with the plugin's own options, a JSON object; left out: they stay as they are")
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errUsage
	}
	var options []byte
	if *optionsFile != "" {
		var err error
		if options, err = os.ReadFile(*optionsFile); err != nil {
			return input(err)
		}
	}
	plugins, err := agent.HostPlugins()
	if err != nil {
		return err
	}
	as, about, err := plugins.Add(ctx, fs.Arg(0), *name, options)
	switch {
	case errors.Is(err, domain.ErrBuiltInTransport):
		return fmt.Errorf("not installed: %s is built into thinkpol: give this one another name with -name", as)
	case errors.Is(err, domain.ErrBadTransportName):
		return fmt.Errorf("not installed: %q can't be a transport's name (a-z, then also 0-9 and -, 32 at most): give it another with -name", as)
	case err != nil:
		return inputAt(err, []string{fs.Arg(0)}, nil)
	}
	_, err = fmt.Fprintf(e.stdout, "%s, version %s, contract %d: installed as the transport %s.\nIt runs once thinkpol restarts: %s.\n",
		agent.Sanitize(about.Name), agent.Sanitize(cmp.Or(about.Version, "unknown")), transportplugin.Handshake.ProtocolVersion, as, howToRestart)
	return err
}
