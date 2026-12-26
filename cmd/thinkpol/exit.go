package main

import (
	"context"
	"flag"
	"fmt"
)

func init() {
	register(command{
		path: "exit",
		args: "[-socket path] [-auto | name]",
		summary: "show the exits the space offers this device, or pick the one its internet traffic leaves by " +
			"(-auto: the space's choice)",
		run: runExit,
	})
}

func runExit(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("exit")
	auto := cmd.Bool("auto", false, "go back to the space's choice")
	c, err := cmd.dial(e, args, func(fs *flag.FlagSet) bool { return fs.NArg() == 0 || fs.NArg() == 1 && !*auto && fs.Arg(0) != "" })
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if cmd.NArg() == 0 && !*auto {
		st, err := c.DeviceStatus(ctx)
		if err != nil {
			return err
		}
		for _, x := range st.GetExits() {
			mark := " "
			if x.GetName() == st.GetExit() {
				mark = "*"
			}
			if _, err := fmt.Fprintf(e.stdout, "%s %s\n", mark, x.GetName()); err != nil {
				return err
			}
		}
		return nil
	}
	st, err := c.SetExit(ctx, cmd.Arg(0))
	return printOutcome(ctx, e, c, st, err)
}
