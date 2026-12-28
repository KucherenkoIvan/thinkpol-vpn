package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
)

func init() {
	register(command{
		path:    "service update",
		args:    "[-force] [-wait d] <new binary> | -rollback [-wait d]",
		summary: "install another thinkpol binary as the service's, keeping the installed one, and put it back unless the agent comes back as it was; as root or an administrator",
		run:     runServiceUpdate,
		// The first SIGINT or SIGTERM ends the wait and puts the replaced
		// binary back; later ones don't kill that halfway.
		ownsSignals: true,
	})
}

func runServiceUpdate(_ context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("service update", flag.ContinueOnError)
	rollback := fs.Bool("rollback", false, "put back the binary the last update or rollback replaced ("+service.PreviousPath+")")
	force := fs.Bool("force", false, "install the binary even if it is the installed one")
	wait := fs.Duration("wait", service.UpdateWait, "how long to wait for the agent to be back as it was before putting the replaced binary back")
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	switch {
	case *wait <= 0,
		*rollback && (fs.NArg() != 0 || *force),
		!*rollback && fs.NArg() != 1:
		return errUsage
	}
	if err := service.CheckRoot(); err != nil {
		return err
	}
	ctx, stop := updateSignals(e)
	defer stop()
	readAgent := func(ctx context.Context) (service.AgentState, error) {
		st, err := localapi.ReadAgentState(ctx, agent.DefaultAPISocket())
		return st, said(err)
	}
	up, err := service.HostUpdater(e.stdout, readAgent, *wait)
	if err != nil {
		return err
	}
	if *rollback {
		return up.Rollback(ctx)
	}
	path, err := filepath.Abs(fs.Arg(0))
	if err == nil {
		path, err = filepath.EvalSymlinks(path)
	}
	if err != nil {
		return input(err)
	}
	return up.Update(ctx, path, *force)
}

// updateSignals is a context cancelled by the first SIGINT or SIGTERM.
// SIGHUP (the terminal or the ssh session gone) and SIGPIPE (its output with
// it) are ignored, by the update and the binaries it runs.
func updateSignals(e env) (context.Context, func()) {
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)
	ctx, cancel := context.WithCancel(context.Background())
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case s := <-sigs:
				if ctx.Err() == nil {
					cancel()
					continue
				}
				_, _ = fmt.Fprintf(e.stderr, "%v: the update is putting the replaced binary back and ends by itself\n", s)
			}
		}
	}()
	return ctx, func() { signal.Stop(sigs); close(done); cancel() }
}
