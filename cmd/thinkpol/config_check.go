package main

import (
	"context"
	"fmt"
)

func init() {
	register(command{
		path:    "config check",
		args:    "[-state dir] [up's flags]",
		summary: "read config.json and the flags as up would, and exit 78 on what up refuses in them (the keys and the map aren't read)",
		run:     runConfigCheck,
	})
}

func runConfigCheck(_ context.Context, e env, args []string) error {
	if _, err := upConfig("config check", e, args); err != nil {
		return err
	}
	_, err := fmt.Fprintln(e.stdout, "ok")
	return err
}
