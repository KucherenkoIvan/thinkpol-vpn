package agent

import (
	"context"
	"errors"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
)

// ErrQuit ends a node's or a Newcomer's adapter: the member quit, and the service
// stays down.
var ErrQuit = errors.New("agent: the member quit")

// HostNotRestoredError is a Quit that left something on the host, so the node runs
// on, disconnected. Left are HostPart names.
type HostNotRestoredError struct{ Left []string }

func (e *HostNotRestoredError) Error() string {
	return "agent: still on the host: " + strings.Join(e.Left, ", ")
}

// dropKillSwitch is a Quit's first step, on the node's goroutine. The crash posture
// holds it no longer.
func (n *Node) dropKillSwitch(ctx context.Context) error {
	n.ks.keep(ctx, false, firewall.KillSwitchRules{}, true)
	if errors.Is(n.ks.failed, errKillSwitchRemove) {
		return &KillSwitchNotEnforcedError{Reason: KillSwitchRemoveFailed}
	}
	return nil
}

// Leave is a Quit's last step, on the node's goroutine, once the tunnel is down.
func (n *Node) Leave() error {
	var left []string
	for _, p := range n.plat.clearDevice() {
		if p.Err != nil {
			n.logs.Error("quitting: still on the host, so the service runs on", "what", p.What, "err", p.Err)
			left = append(left, p.name)
		}
	}
	if len(left) > 0 {
		return &HostNotRestoredError{Left: left}
	}
	return nil
}

// Quit ends the service; a joining goes on at the next start.
func (n *Newcomer) Quit(context.Context) error {
	n.mu.Lock()
	if n.joining != nil && n.joining.Progress().State == JoinJoined {
		n.mu.Unlock()
		return ports.ErrNotRunning // a node takes over
	}
	n.quit = true
	n.cancel()
	n.changedLocked()
	n.mu.Unlock()
	<-n.stopped
	return nil
}
