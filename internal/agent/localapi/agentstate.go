package localapi

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// ReadAgentState is the running agent's state as `service update`
// compares it, read from the local API at socket.
func ReadAgentState(ctx context.Context, socket string) (service.AgentState, error) {
	c, err := Dial(socket)
	if err != nil {
		return service.AgentState{}, err
	}
	defer func() { _ = c.Close() }()
	st, err := c.Status(ctx)
	if err != nil {
		return service.AgentState{}, err
	}
	return agentState(st), nil
}

func agentState(st *localapiv1.Status) service.AgentState {
	out := service.AgentState{
		Version: st.GetAgentVersion(), Mode: ModeOf(st.GetMode()), Connection: ConnectionOf(st.GetConnection()),
		Crashed: st.GetLastRunCrashed(),
	}
	for _, w := range st.GetWorkers() {
		out.WorkerStarts += uint64(w.GetStarts())
		if w.GetReady() {
			out.ReadySpaces = append(out.ReadySpaces, w.GetSpaceId())
		}
	}
	return out
}
