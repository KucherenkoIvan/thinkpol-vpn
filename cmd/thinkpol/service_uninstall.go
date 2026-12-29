package main

import (
	"context"
	"flag"
	"fmt"
	"runtime"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
)

func init() {
	register(command{
		path:    "service uninstall",
		summary: "stop the service and remove it, its binary and tpol (its group and the node's keys and map stay); as root or an administrator",
		run:     runServiceUninstall,
	})
}

func runServiceUninstall(ctx context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("service uninstall", flag.ContinueOnError)
	force := fs.Bool("force", false, "remove the service and its binary even if undoing what a crashed agent left fails (what is left is reported)")
	spaces, window := false, false
	if runtime.GOOS == "windows" {
		fs.BoolVar(&spaces, "spaces", false, "remove the group, and the node's spaces, keys and settings, too")
		fs.BoolVar(&window, "window", false, "say in a window how it went")
	}
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errUsage
	}
	err := uninstallService(ctx, e, *force, spaces)
	switch {
	case !window:
	case err != nil:
		service.Say("Couldn’t remove all of thinkpol.\n\n"+said(err).Error(), true)
	case spaces:
		service.Say("thinkpol is removed, with this PC’s spaces and keys.", false)
	default:
		service.Say("thinkpol is removed. This PC’s spaces and keys are kept: a later install finds them.", false)
	}
	return err
}

func uninstallService(ctx context.Context, e env, force, spaces bool) error {
	if err := service.CheckRoot(); err != nil {
		return err
	}
	in, err := service.HostInstaller(e.stdout, platform())
	if err != nil {
		return err
	}
	if err := in.Uninstall(ctx, force); err != nil || !spaces {
		return err
	}
	if err := service.RemoveSpaces(ctx); err != nil {
		return fmt.Errorf("the service is removed, but not all of its spaces, keys and settings: %w", err)
	}
	return nil
}
