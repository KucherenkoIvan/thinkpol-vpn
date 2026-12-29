package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"runtime"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
)

func init() {
	register(command{
		path:    "service install",
		args:    "[-user name] [-mode tunnel|lan|-isolation supervisor|container [-allow list] [-transports list]]",
		summary: "run this node as a service (systemd, launchd, Windows), started at boot, and make tpol, short for thinkpol; first writing its config.json as config init does if it has none; as root or an administrator",
		run:     runServiceInstall,
	})
}

func runServiceInstall(ctx context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("service install", flag.ContinueOnError)
	connect := fs.String("connect-on-boot", "", "removed: thinkpol connect-on-boot on|off, once the service runs")
	user := fs.String("user", service.InstallingUser(), "added to the thinkpol group, which may use the local API; empty: no one")
	config := agent.BindInitFlags(fs)
	app, window := service.App{Version: resolveVersion()}, false
	if runtime.GOOS == "windows" {
		fs.StringVar(&app.Dir, "app", "", "the desktop app's folder, to install it too")
		fs.StringVar(&app.List, "app-files", "", "the SHA-256 of its files.sha256")
		fs.BoolVar(&window, "window", false, "say in a window why it failed")
	}
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if *connect != "" {
		return errConnectOnBootMoved
	}
	if fs.NArg() > 0 {
		return errUsage
	}
	err := installService(ctx, e, service.Options{User: *user, Config: config, App: app})
	if err != nil && window {
		what := "Couldn’t install thinkpol."
		if app.Dir == "" {
			what = "Couldn’t allow this user."
		}
		return failedInWindow(what, err)
	}
	return err
}

var errUnsaid = errors.New("no window could say so")

// failedInWindow says it in one. The program that waits says something itself after errUnsaid.
func failedInWindow(what string, err error) error {
	if service.Say(what+"\n\n"+said(err).Error(), true) != nil {
		return fmt.Errorf("%w: %w", errUnsaid, err)
	}
	return err
}

func installService(ctx context.Context, e env, opts service.Options) error {
	if err := service.CheckRoot(); err != nil {
		return err
	}
	in, err := service.HostInstaller(e.stdout, platform())
	if err != nil {
		return err
	}
	return in.Install(ctx, opts)
}
