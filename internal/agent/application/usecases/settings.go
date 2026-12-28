package usecases

import (
	"sync/atomic"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// SettingsQuery is what the node runs with. Any goroutine may ask.
type SettingsQuery struct {
	Choices  ports.Choices  // nil in a server's worker
	Defaults domain.Choices // config.json's
	// FailClosed and LinksMarked are domain.KillSwitchSettings'.
	FailClosed, LinksMarked bool
	// SuspendIdleLinks is the built-in choice of it.
	SuspendIdleLinks bool
	// PicksApps: some of the machine's apps can stay outside the tunnel.
	PicksApps bool
	// RoutesSites: a connection goes by the site's name, where a rule has it.
	RoutesSites bool

	space atomic.Pointer[domain.Choices] // TakeDefaults's
}

func (q *SettingsQuery) member() domain.Choices {
	if q.Choices == nil {
		return domain.Choices{}
	}
	return q.Choices.Get()
}

func (q *SettingsQuery) Settings() domain.Settings {
	var space domain.Choices
	if s := q.space.Load(); s != nil {
		space = *s
	}
	s := domain.Settle(q.member(), q.Defaults, space)
	if s.Sources["suspend_idle_links"] == domain.BuiltIn {
		s.SuspendIdleLinks = q.SuspendIdleLinks
	}
	if !q.PicksApps {
		s.Rules.Apps = nil
		delete(s.Sources, "apps")
	}
	return s
}

func (q *SettingsQuery) KillSwitchSettings() domain.KillSwitchSettings {
	k := q.Settings().KillSwitchSettings()
	k.FailClosed, k.LinksMarked = q.FailClosed, q.LinksMarked
	return k
}

// KillSwitchInNoSpace goes by what the member chose for the machine alone, whose mode no space
// says.
func (q *SettingsQuery) KillSwitchInNoSpace() domain.KillSwitchSettings {
	on := q.member().KillSwitch
	return domain.KillSwitchSettings{On: on != nil && *on, AllowLocalNetwork: q.Settings().AllowLocalNetwork, LinksMarked: q.LinksMarked}
}

// AsksRouter is whether a p2p link may have the router open a port.
func (q *SettingsQuery) AsksRouter() bool { return q.KillSwitchSettings().AllowsRouter() }
