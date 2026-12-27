package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
)

func init() {
	register(command{
		path:    "prepare",
		args:    "<folder>",
		summary: "put this program under Program Files and the folder's node.key, space.pub and map.bin where up reads them, all closed to other users; in an elevated terminal",
		run:     runPrepare,
	})
}

func runPrepare(_ context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("prepare", flag.ContinueOnError)
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errUsage
	}
	if !agent.IsRoot() {
		return agent.ErrPrepareNeedsRoot
	}
	cfg := agent.DefaultConfig()
	if err := agent.InstallSpace(cfg, fs.Arg(0)); err != nil {
		return err
	}
	binary, err := service.PlaceBinary()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(e.stdout, "wrote %s and %s\n", binary, filepath.Join(cfg.DataDir, agent.SpaceDir))
	return err
}
