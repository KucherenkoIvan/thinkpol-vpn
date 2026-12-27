// Command thinkpol is the one thinkpol-vpn binary: node agent, client
// service, CLI and admin panel.
//
// Command files are composition roots: they parse flags, build adapters and
// call into internal/, nothing more. A command returns an error and never
// picks its exit code: exitCode maps failures to BSD sysexits, the contract
// scripts branch on. A command marks the inputs it names (input, inputAt):
// only those make 66 and 77 of a missing or unreadable file.
//
//archcheck:ignore entry-past-use-cases a command asks the running service over its local API, whose handlers call the use cases, or sets up this machine
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
)

func main() {
	args := os.Args[1:]
	e := env{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr}
	// app.RunWith owns SIGINT/SIGTERM for most of these: a second handler would
	// swallow the signal that force-quits a hung shutdown.
	if c, _, ok := matchCommand(args); ok && c.ownsSignals {
		if c.path == "up" {
			byManager, err := service.RunByManager(crashTracePath(), func(ctx context.Context, stderr *os.File) int {
				e.stderr = stderr
				return run(ctx, e, args)
			})
			if err != nil {
				_, _ = fmt.Fprintf(e.stderr, "thinkpol up: as a Windows service: %v\n", err)
				os.Exit(exitFailure)
			}
			if byManager {
				return
			}
		}
		os.Exit(run(context.Background(), e, args))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// After the first signal, restore the default handling so a second
	// Ctrl-C kills a command that is slow to shut down.
	context.AfterFunc(ctx, stop)
	code := run(ctx, e, args)
	stop()
	os.Exit(code)
}
