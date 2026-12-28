//go:build !windows

// Labplugin is a transport plugin that carries its links over udp. From a SIGUSR1 on they
// can't be suspended, until a SIGUSR2; it writes "suspended" to standard error when one is.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program/programtest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/transportplugin"
)

func main() {
	p := &programtest.Plugin{
		Over:      udp.New(udp.Options{}),
		OnSuspend: func(dialed bool) { fmt.Fprintf(os.Stderr, "suspended, dialed: %v\n", dialed) },
	}
	said := make(chan os.Signal, 1)
	signal.Notify(said, syscall.SIGUSR1, syscall.SIGUSR2)
	go func() {
		for s := range said {
			p.Refuse(s == syscall.SIGUSR1)
			fmt.Fprintf(os.Stderr, "refuses: %v\n", s == syscall.SIGUSR1)
		}
	}()
	transportplugin.Serve(p)
}
