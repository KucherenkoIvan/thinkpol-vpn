package localapi

import (
	"reflect"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// What `service update` compares is what the agent's status says, read
// back off the wire: its version, mode, tunnel, crashed last run, and
// a server's ready workers and their starts.
func TestTheAgentStateIsTheStatusReadBack(t *testing.T) {
	a, b := netmap.SpaceID{0xab}, netmap.SpaceID{0xcd}
	for name, tc := range map[string]struct {
		st   agent.Status
		want service.AgentState
	}{
		"a device starting, its last run crashed": {
			st:   agent.Status{Connection: domain.ConnectionStarting, LastRunCrashed: true},
			want: service.AgentState{Version: "v9", Connection: domain.ConnectionStarting, Crashed: true},
		},
		"a device running": {
			st:   agent.Status{Connection: domain.ConnectionRunning},
			want: service.AgentState{Version: "v9", Connection: domain.ConnectionRunning},
		},
		"a device stopped": {
			st:   agent.Status{Connection: domain.ConnectionStopped},
			want: service.AgentState{Version: "v9", Connection: domain.ConnectionStopped},
		},
		"a device retrying": {
			st:   agent.Status{Connection: domain.ConnectionRetrying},
			want: service.AgentState{Version: "v9", Connection: domain.ConnectionRetrying},
		},
		"a device removed": {
			st:   agent.Status{Connection: domain.ConnectionRemoved},
			want: service.AgentState{Version: "v9", Connection: domain.ConnectionRemoved},
		},
		"a server serving, one worker ready": {
			st: agent.Status{Isolation: supervisor.IsolationContainer, Connection: domain.ConnectionServing, Workers: []ports.WorkerStatus{
				{Space: a, Ready: true, Starts: 2}, {Space: b, Ready: false, Starts: 3},
			}},
			want: service.AgentState{Version: "v9", ClosedOff: true, Connection: domain.ConnectionServing,
				ReadySpaces: []string{idString(a)}, WorkerStarts: 5},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := agentState(statusProto(tc.st, "v9")); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
