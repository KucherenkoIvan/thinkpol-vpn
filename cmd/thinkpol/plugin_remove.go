package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/localapi"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

func init() {
	register(command{
		path:    "plugin remove",
		args:    "[-socket path] <name>",
		summary: "remove a transport plugin, after saying which links use it and asking; as root",
		run:     runPluginRemove,
	})
}

func runPluginRemove(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("plugin remove")
	st, err := pluginStatus(ctx, cmd, e, args, func(fs *flag.FlagSet) bool { return fs.NArg() == 1 })
	if err != nil && !errors.Is(err, localapi.ErrServiceDown) {
		return err
	}
	name := cmd.Arg(0)
	kept, err := agent.HostPlugins().Remove(name, func() bool { return confirm(e, linksText(st, name)+" Remove it? [y/N] ") })
	if err != nil {
		return err
	}
	if kept != "" {
		kept = "\nIts program stays, as it wasn't put there by `thinkpol plugin add`: " + kept
	}
	_, err = fmt.Fprintf(e.stdout, "%s is removed. It runs until thinkpol restarts: %s.%s\n", name, howToRestart, kept)
	return err
}

func linksText(st *localapiv1.Status, name string) string {
	nodes, known := localapi.LinksOver(st, name)
	switch {
	case st == nil:
		return "thinkpol isn't running, so no link uses " + name + " now."
	case !known:
		return "The links over " + name + " aren't known now; they would go down."
	case len(nodes) == 0:
		return "No link uses " + name + " now."
	}
	return fmt.Sprintf("Links over %s, which go down: %s. A machine with another way there keeps its connection.", name, strings.Join(nodes, ", "))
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
