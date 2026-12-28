package usecases

import (
	"context"
	"errors"
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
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
	if !c.Member.KeepsHostAsFound() {
		st.LocalNetwork, st.Active = localNetwork, c.Conn.Holds(k)
		var err error
		if st.Active {
			entries, routed := c.Plane.Entries()
			err = c.KillSwitch.Hold(ctx, c.Conn.MayLeave(k, routed, entries, localNetwork), due)
			st.Error = domain.KillSwitchApplyFailed
		} else {
			err = c.KillSwitch.Remove()
			st.Error = domain.KillSwitchRemoveFailed
		}
		switch {
		case err == nil:
			st.Enforced, st.Error = true, ""
		case errors.Is(err, ports.ErrKillSwitchUnsupported):
			st.Error = domain.KillSwitchUnsupported
		}
	}
	c.Report.KillSwitch(st)
	if st.Error != "" {
		return &domain.KillSwitchNotEnforcedError{Reason: st.Error}
	}
	return nil
}
