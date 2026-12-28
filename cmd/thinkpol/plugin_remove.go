package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

func init() {
	register(command{
		path:    "plugin remove",
		args:    "[-socket path] <name>",
		summary: "remove a transport plugin, after saying which links use it and asking; as root",
		// Ctrl-C at the question ends it.
		ownsSignals: true,
		run:         runPluginRemove,
	})
}

func runPluginRemove(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("plugin remove")
	st, err := pluginStatus(ctx, cmd, e, args, func(fs *flag.FlagSet) bool { return fs.NArg() == 1 })
	if err != nil && localapi.RefusalIn(err).Code != localapi.ServiceDown {
		return err
	}
	name := cmd.Arg(0)
	plugins, err := agent.HostPlugins()
	if err != nil {
		return err
	}
	err = plugins.Remove(name, func() error {
		if !confirm(e, linksText(st, name)+" Remove it? [y/N] ") {
			return errors.New("nothing changed")
		}
		return nil
	})
	if errors.Is(err, domain.ErrNoPlugin) {
		return fmt.Errorf("no plugin %q: `thinkpol plugin list` shows them", name)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(e.stdout, "%s is removed. It runs until thinkpol restarts: %s.\n", name, howToRestart)
	return err
}

func linksText(st *localapiv1.Status, name string) string {
	nodes, known := localapi.LinksOver(st, name)
	switch {
	case !known:
		return "thinkpol doesn't say which links use " + name + " now; they go down."
	case len(nodes) == 0:
		return "No link uses " + name + " now."
	}
	return fmt.Sprintf("Links over %s, which go down: %s. A node with another way there keeps its connection.", name, strings.Join(nodes, ", "))
}

func confirm(e env, question string) bool {
	_, _ = fmt.Fprint(e.stdout, question)
	answer, _ := bufio.NewReader(e.stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true
	}
	return false
}
