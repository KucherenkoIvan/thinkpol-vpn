package main

import (
	"context"
	"flag"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
)

func init() {
	register(command{
		path:    "service allow",
		args:    "[-user name]",
		summary: "let one more user of this machine use the service, which goes on meanwhile; as an administrator",
		run:     runServiceAllow,
	})
}

func runServiceAllow(ctx context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("service allow", flag.ContinueOnError)
	user := fs.String("user", service.InstallingUser(), "their name")
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if fs.NArg() > 0 || *user == "" {
		return errUsage
	}
	if err := service.CheckRoot(); err != nil {
		return err
	}
	if err := service.Allow(ctx, *user); err != nil {
		return err
	}
	return localapi.AdmitMembers(ctx, agent.DefaultConfig().APISocket, service.Group)
}

// bindAppFlags are the desktop app's own, when it installs the service and itself.
func bindAppFlags(fs *flag.FlagSet) func() *service.App {
	var app service.App
	fs.StringVar(&app.Dir, "app", "", "the desktop app's folder, to install it too")
	fs.StringVar(&app.List, "app-files", "", "the SHA-256 of its files.sha256")
	fs.StringVar(&app.Program, "app-program", "", "the SHA-256 of its thinkpol-tray.exe")
	return func() *service.App {
		if app.Dir == "" {
			return nil
		}
		return &app
	}
}
