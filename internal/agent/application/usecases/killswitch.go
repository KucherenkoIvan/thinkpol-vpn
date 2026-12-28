package usecases

import (
	"context"
	"errors"
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

var ErrKillSwitchNotEnforced = errors.New("agent: the kill switch is not enforced")

// KillSwitchNotEnforcedError: what was chosen is stored and acted on, but the kill switch
// isn't as meant, and the node tries again. errors.Is finds ErrKillSwitchNotEnforced in it.
type KillSwitchNotEnforcedError struct{ Reason domain.KillSwitchError }

func (e *KillSwitchNotEnforcedError) Error() string {
	return ErrKillSwitchNotEnforced.Error() + ": " + string(e.Reason)
}

func (e *KillSwitchNotEnforcedError) Is(target error) bool { return target == ErrKillSwitchNotEnforced }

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
		return &KillSwitchNotEnforcedError{Reason: st.Error}
	}
	return nil
}
