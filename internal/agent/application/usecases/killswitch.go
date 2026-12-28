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
	st := domain.KillSwitchStatus{On: k.On, AllowLocalNetwork: k.AllowLocalNetwork, Error: domain.KillSwitchNotApplied}
	if c.Member.KeepsHostAsFound() {
		return show(c.Report, st)
	}
	st.LocalNetwork, st.Active = localNetwork, c.Conn.Holds(k)
	entries, routed := c.Plane.Entries()
	return put(ctx, c.KillSwitch, c.Report, st, c.Conn.MayLeave(k, routed, entries, localNetwork), due)
}

// put has the kill switch hold or go, by st.Active, and shows how that went.
func put(ctx context.Context, to ports.KillSwitch, r ports.Report, st domain.KillSwitchStatus, l domain.MayLeave, due bool) error {
	var err error
	if st.Active {
		err, st.Error = to.Hold(ctx, l, due), domain.KillSwitchApplyFailed
	} else {
		err, st.Error = to.Remove(), domain.KillSwitchRemoveFailed
	}
	switch {
	case err == nil:
		st.Enforced, st.Error = true, ""
	case errors.Is(err, ports.ErrKillSwitchUnsupported):
		st.Error = domain.KillSwitchUnsupported
	}
	return show(r, st)
}

func show(r ports.Report, st domain.KillSwitchStatus) error {
	r.KillSwitch(st)
	if st.Error != "" {
		return &domain.KillSwitchNotEnforcedError{Reason: st.Error}
	}
	return nil
}

// FollowKillSwitch puts the kill switch of a machine in no space as the member chose. While it
// holds, what the joining sends passes, and nothing that a node let by.
//
//archcheck:ignore command-without-aggregate a machine in no space has none
func (c *JoinCommands) FollowKillSwitch() error {
	c.following.Lock()
	defer c.following.Unlock()
	k := c.Settings.KillSwitchInNoSpace()
	st := domain.KillSwitchStatus{On: k.On, AllowLocalNetwork: k.AllowLocalNetwork, Active: k.On, LocalNetwork: k.LocalNetwork(netmap.Section{}, c.Subnets)}
	return put(context.Background(), c.KillSwitch, c.Report, st, k.JoiningMayLeave(st.LocalNetwork), false)
}

// SetKillSwitch stores the choice for a machine in no space. The next start puts it in place,
// and the status says whether that worked.
func (c *JoinCommands) SetKillSwitch(ctx context.Context, on bool) error {
	return c.Restart(ctx, func() error { return c.chooseKillSwitch(on) })
}

func (c *JoinCommands) chooseKillSwitch(on bool) error {
	if err := c.Settings.Choices.Change(domain.Choices{KillSwitch: &on}); err != nil {
		return err
	}
	c.Log.Info("the device's choice set", "kill_switch", on)
	c.Report.KillSwitch(domain.KillSwitchStatus{On: on, Error: domain.KillSwitchNotApplied})
	return nil
}
