package main

import (
	"context"
	"flag"
	"io"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

func init() {
	register(command{
		path: "node keys",
		args: "< space.pub",
		summary: "make this machine's own keys as a node of the space whose public file is on the input, unless it has them, " +
			"and print the public ones, for the map builder; as root or an administrator",
		run: runNodeKeys,
	})
}

func runNodeKeys(_ context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("node keys", flag.ContinueOnError)
	cfg := agent.DefaultConfig()
	fs.StringVar(&cfg.DataDir, "data", cfg.DataDir, "the node's data directory")
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errUsage
	}
	trust, err := io.ReadAll(io.LimitReader(e.stdin, 4<<10))
	if err != nil {
		return err
	}
	public, err := agent.MakeNodeKeys(cfg, trust)
	if err != nil {
		return err
	}
	_, err = e.stdout.Write(public)
	return err
}
