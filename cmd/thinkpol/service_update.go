package main

import (
	"context"
	"flag"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

func init() {
	register(command{
		path:    "service update",
		args:    "[-force] [-wait d] <new binary> | -rollback",
		summary: "install another thinkpol binary as the service's, keeping the installed one, and put it back unless the agent comes back as it was; as root",
		run:     runServiceUpdate,
	})
}

func runServiceUpdate(ctx context.Context, e env, args []string) error {
	fs := flag.NewFlagSet("service update", flag.ContinueOnError)
	rollback := fs.Bool("rollback", false, "put back the binary the last update or rollback replaced ("+service.PreviousPath+")")
	force := fs.Bool("force", false, "install the binary even if it is the installed one")
	wait := fs.Duration("wait", service.UpdateWait, "how long to wait for the agent to be back as it was before putting the replaced binary back")
	if err := parseFlags(fs, e, args); err != nil {
		return err
	}
	if *rollback && (fs.NArg() != 0 || *force) || !*rollback && fs.NArg() != 1 || *wait <= 0 {
		return errUsage
	}
	if err := service.CheckRoot(); err != nil {
		return err
	}
	up, err := service.HostUpdater(e.stdout, readAgentState)
	if err != nil {
		return err
	}
	up.Wait = *wait
	if *rollback {
		return up.Rollback(ctx)
	}
	path, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		return inputError{err}
	}
	return up.Update(ctx, path, *force)
}

// readAgentState is the running agent's state as an update compares it,
// read from the local API at its default socket.
func readAgentState(ctx context.Context) (service.AgentState, error) {
	c, err := localapi.Dial(agent.DefaultAPISocket())
	if err != nil {
		return service.AgentState{}, err
	}
	defer func() { _ = c.Close() }()
	st, err := c.Status(ctx)
	if err != nil {
		return service.AgentState{}, err
	}
	out := service.AgentState{Version: st.GetAgentVersion(), Mode: agent.ModeDevice}
	if st.GetMode() == localapiv1.Mode_MODE_SERVER {
		out.Mode = agent.ModeServer
	}
	switch st.GetConnection() {
	case localapiv1.Connection_CONNECTION_CONNECTING:
		out.Connection = agent.Connecting
	case localapiv1.Connection_CONNECTION_CONNECTED:
		out.Connection = agent.Connected
	case localapiv1.Connection_CONNECTION_SERVING:
		out.Connection = agent.Serving
	default:
		out.Connection = agent.Disconnected
	}
	for _, w := range st.GetWorkers() {
		if w.GetReady() {
			out.ReadySpaces = append(out.ReadySpaces, w.GetSpaceId())
		}
	}
	return out, nil
}
