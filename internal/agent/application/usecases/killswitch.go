package usecases

import (
	"context"
	"errors"
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// sendLocalNetworkDirect follows the toggle, and the device to another network.
func (c *DeviceCommands) sendLocalNetworkDirect() (k domain.KillSwitchSettings, localNetwork []netip.Prefix) {
	k = c.KillSwitchSettings()
	if c.Host != nil {
		localNetwork = k.LocalNetwork(c.Member.Section(), c.Host.Subnets)
		c.Plane.SendDirect(localNetwork)
	}
	return k, localNetwork
}

func (c *DeviceCommands) followKillSwitch(ctx context.Context, due bool) error {
	if c.KillSwitch == nil {
		return nil // a server's worker
	}
	k, localNetwork := c.sendLocalNetworkDirect()
	if c.Member.KeepsHostAsFound() {
		st := domain.KillSwitchStatus{On: k.On, AllowLocalNetwork: k.AllowLocalNetwork, Error: domain.KillSwitchNotApplied}
		c.Report.KillSwitch(st)
		return &domain.KillSwitchNotEnforcedError{Reason: st.Error}
	}
	if !c.Conn.Holds(k) {
		return removeKillSwitch(c.KillSwitch, c.Report, k, localNetwork)
	}
	entries, routed := c.Plane.Entries()
	return hold(ctx, c.KillSwitch, c.Report, k, c.Conn.MayLeave(k, routed, entries, localNetwork), localNetwork, due)
}

func hold(ctx context.Context, to ports.KillSwitch, r ports.Report, k domain.KillSwitchSettings, l domain.MayLeave, localNetwork []netip.Prefix, due bool) error {
	return report(r, k, domain.KillSwitchStatus{LocalNetwork: localNetwork, Active: true, Error: domain.KillSwitchApplyFailed}, to.Hold(ctx, l, due))
}

func removeKillSwitch(from ports.KillSwitch, r ports.Report, k domain.KillSwitchSettings, localNetwork []netip.Prefix) error {
	return report(r, k, domain.KillSwitchStatus{LocalNetwork: localNetwork, Error: domain.KillSwitchRemoveFailed}, from.Remove())
}

// report tells how it went; st.Error is what an err means.
func report(r ports.Report, k domain.KillSwitchSettings, st domain.KillSwitchStatus, err error) error {
	st.On, st.AllowLocalNetwork = k.On, k.AllowLocalNetwork
	switch {
	case err == nil:
		st.Enforced, st.Error = true, ""
	case errors.Is(err, ports.ErrKillSwitchUnsupported):
		st.Error = domain.KillSwitchUnsupported
	}
	r.KillSwitch(st)
	if st.Error != "" {
		return &domain.KillSwitchNotEnforcedError{Reason: st.Error}
	}
	return nil
}

// FollowKillSwitch puts the kill switch of a machine in no space as its member chose, and
// lets by what the joining sends then. What an earlier run let by for its space goes.
func (c *JoinCommands) FollowKillSwitch(ctx context.Context) error {
	if c.KillSwitch == nil {
		return nil
	}
	k := c.Settings.KillSwitchInNoSpace()
	localNetwork := k.LocalNetwork(netmap.Section{}, c.Subnets)
	if !k.On {
		return removeKillSwitch(c.KillSwitch, c.Report, k, localNetwork)
	}
	return hold(ctx, c.KillSwitch, c.Report, k, k.JoiningMayLeave(localNetwork), localNetwork, true)
}

// SetKillSwitch is DeviceCommands' on a machine in no space, which a kill switch that stays on
// would keep off the network. A joining that is under way goes on after it.
func (c *JoinCommands) SetKillSwitch(ctx context.Context, on bool) error {
	if err := c.Settings.Choices.Change(domain.Choices{KillSwitch: &on}); err != nil {
		return err
	}
	c.Log.Info("the device's choice set", "kill_switch", on)
	done := make(chan error, 1)
	c.mu.Lock()
	c.toggled = append(c.toggled, done)
	c.cancel()
	c.changedLocked()
	c.mu.Unlock()
	select {
	case err := <-done:
		return err
	case <-c.stopped:
		return domain.ErrNotRunning
	}
}
