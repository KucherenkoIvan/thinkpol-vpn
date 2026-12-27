package domain

import (
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Mode is what a device takes into the tunnel.
type Mode string

const (
	// ModeTunnel takes everything but what the rules send direct.
	ModeTunnel Mode = "tunnel"
	// ModeLAN takes the other nodes' overlay addresses alone. The rules, chains and
	// split tunnel don't apply, the kill switch is kept but not applied, and there is no
	// IPv6 leak guard.
	ModeLAN Mode = "lan"
)

// Choices are what somebody chose for a device, a member or its owner in config.json; nil
// is no choice. One to make or change is Choices with that one alone.
type Choices struct {
	// ConnectOnBoot is PRD D5.
	ConnectOnBoot *bool
	Mode          *Mode
	SplitTunnel   *rules.SplitTunnel
	// Exit "" is the space's.
	Exit         *string
	AddressRules *[]netmap.Rule
	// Transports are by entry node.
	Transports TransportChoices
	// KillSwitch and AllowLocalNetwork are docs/design/security.md "Kill switch".
	KillSwitch, AllowLocalNetwork *bool
}

// Settings are what a device runs with.
type Settings struct {
	ConnectOnBoot bool
	Mode          Mode
	// Rules are docs/design/routing.md "Routing rules and DNS".
	Rules                         rules.Local
	Transports                    TransportChoices
	KillSwitch, AllowLocalNetwork bool
}

// Settle is the one place that says whose choice stands: the member's, else the owner's in
// config.json, else the built-in one.
func Settle(member, owner Choices) Settings {
	return Settings{Mode: ModeTunnel}.with(owner).with(member)
}

func (s Settings) with(c Choices) Settings {
	take(&s.ConnectOnBoot, c.ConnectOnBoot)
	take(&s.Mode, c.Mode)
	take(&s.Rules.SplitTunnel, c.SplitTunnel)
	take(&s.Rules.Exit, c.Exit)
	take(&s.Rules.Rules, c.AddressRules)
	take(&s.KillSwitch, c.KillSwitch)
	take(&s.AllowLocalNetwork, c.AllowLocalNetwork)
	if len(c.Transports) > 0 {
		s.Transports = c.Transports
	}
	return s
}

func take[T any](to *T, chosen *T) {
	if chosen != nil {
		*to = *chosen
	}
}

func PickSplitTunnel(name string) (Choices, error) {
	v, err := rules.ParseSplitTunnel(name)
	if err != nil {
		return Choices{}, ErrUnknownSplitTunnel
	}
	return Choices{SplitTunnel: &v}, nil
}

// PickMode has last, the last section the node had: it may be back in the space with it.
func PickMode(last netmap.Section, m Mode) (Choices, error) {
	if m == ModeTunnel && rules.Exit(last.Rules, last.Presets) == "" {
		return Choices{}, ErrNoExit
	}
	return Choices{Mode: &m}, nil
}

// PickExit picks one of the exits s offers, or the space's (empty).
func PickExit(s netmap.Section, exit string) (Choices, error) {
	if exit != "" && !slices.Contains(s.Presets.Exits, exit) {
		return Choices{}, ErrUnknownExit
	}
	return Choices{Exit: &exit}, nil
}
