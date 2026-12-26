package agent

import (
	"context"
	"errors"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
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

// Quit turns the kill switch off, disconnects and ends the node with nothing of
// it left on the host; the node's adapter then returns ErrQuit. It returns once
// the node has ended, or why it runs on. It goes on without its caller.
//
// A kill switch that can't be removed fails it before the tunnel goes, which
// would leave the machine blocked. A node that ends meanwhile for another reason
// (ErrNotRunning) comes back disconnected, the kill switch off.
func (n *Node) Quit(ctx context.Context) error {
	if n.Mode() == ModeServer {
		return ErrServerMode
	}
	off := false
	n.settingsMu.Lock()
	err := n.setPreference(func(p *preferencesv1.Preferences) { p.KillSwitch = &off })
	n.settingsMu.Unlock()
	if err != nil {
		return err
	}
	n.record(func() bool { return false }) // as Disconnect does
	if _, err := n.ask(context.WithoutCancel(ctx), connectRequest{quit: true}); err != nil {
		if !errors.Is(err, ErrNotRunning) {
			n.record(func() bool { return n.choice })
		}
		return err
	}
	<-n.stopped
	return nil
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

// leaveHost is a Quit's last step, on the node's goroutine, once the tunnel is down.
func (n *Node) leaveHost() error {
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
	// Nothing puts it back as the node ends, a toggle stored meanwhile included.
	n.ks = killSwitchKeeper{log: n.ks.log}
	n.quit = true
	return nil
}

// Quit ends the service; a joining goes on at the next start.
func (n *Newcomer) Quit(context.Context) error {
	n.mu.Lock()
	if n.joining != nil && n.joining.progress.State == JoinJoined {
		n.mu.Unlock()
		return ErrNotRunning // a node takes over
	}
	n.quit = true
	n.cancel()
	n.changedLocked()
	n.mu.Unlock()
	<-n.stopped
	return nil
}
