//go:build !windows

package main

import (
	"flag"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
)

// bindAppFlags adds none: the desktop app installs the service only on Windows.
func bindAppFlags(*flag.FlagSet) func() *service.App { return func() *service.App { return nil } }
