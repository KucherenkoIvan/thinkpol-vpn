package domain

import (
	"net/netip"
	"slices"
	"time"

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

// Choices are what somebody chose for a node: its member, its owner in config.json, or the
// space's admin in the map; nil is no choice. One to make or change is Choices with that
// one alone.
type Choices struct {
	// ConnectOnBoot is whether the first start of a boot, and one after a quit, connects.
	ConnectOnBoot *bool
	Mode          *Mode
	SplitTunnel   *rules.SplitTunnel
	// Exit "" is the space's.
	Exit         *string
	AddressRules *[]netmap.Rule
	// Apps are rules.Local's.
	Apps *[]string
	// Transports are by entry node.
	Transports TransportChoices
	// KillSwitch and AllowLocalNetwork are docs/design/security.md "Kill switch".
	KillSwitch, AllowLocalNetwork *bool

	// The rest a member has no say in.
	DNSUpstreams   *[]netip.AddrPort
	RedialInterval *time.Duration
	// SuspendIdleLinks: a link with nothing to say is closed until there is.
	SuspendIdleLinks *bool
	// Links are by transport. An end of an IdleCheck that is zero is the transport's.
	Links map[string]netmap.LinkTiming
}

// SpaceChoices are those that the node's section has.
func SpaceChoices(s netmap.Section) Choices {
	d := s.Node.Defaults
	c := Choices{KillSwitch: d.KillSwitch, AllowLocalNetwork: d.AllowLocalNetwork, ConnectOnBoot: d.ConnectOnBoot, RedialInterval: d.RedialInterval, Links: d.Links,
		SuspendIdleLinks: d.SuspendIdleLinks}
	if v, err := rules.ParseSplitTunnel(d.SplitTunnel); err == nil {
		c.SplitTunnel = &v
	}
	if len(d.DNSUpstreams) > 0 {
		c.DNSUpstreams = &d.DNSUpstreams
	}
	if len(d.Apps) > 0 {
		c.Apps = &d.Apps
	}
	return c
}

// Source is whose choice stands.
type Source string

const (
	FromMember Source = "member"
	FromConfig Source = "config_file"
	FromSpace  Source = "space"
	BuiltIn    Source = "built_in"
)

// Settings are what a node runs with.
type Settings struct {
	ConnectOnBoot bool
	Mode          Mode
	// Rules are docs/design/routing.md "Routing rules and DNS".
	Rules                         rules.Local
	Transports                    TransportChoices
	KillSwitch, AllowLocalNetwork bool
	// DNSUpstreams empty are what the OS used.
	DNSUpstreams     []netip.AddrPort
	RedialInterval   time.Duration
	SuspendIdleLinks bool
	// Links leave out what is the transport's own.
	Links map[string]netmap.LinkTiming
	// Sources are by the setting's key in config.json, without "defaults.". A
	// transport's timings that are its own are left out.
	Sources map[string]Source
}

var builtIn = Choices{
	ConnectOnBoot: new(false), Mode: new(ModeTunnel), SplitTunnel: new(rules.SplitTunnelSpace), Exit: new(""), AddressRules: new([]netmap.Rule), Apps: new([]string),
	KillSwitch: new(false), AllowLocalNetwork: new(false), DNSUpstreams: new([]netip.AddrPort), RedialInterval: new(time.Duration), SuspendIdleLinks: new(false),
}

// Settle is the one place that says whose choice stands: the member's, else the owner's in
// config.json, else the space's, else the built-in one.
func Settle(member, owner, space Choices) Settings {
	s := Settings{Links: map[string]netmap.LinkTiming{}, Sources: map[string]Source{}}
	s.take(builtIn, BuiltIn)
	s.take(space, FromSpace)
	s.take(owner, FromConfig)
	s.take(member, FromMember)
	return s
}

func (s *Settings) take(c Choices, from Source) {
	take(s, &s.ConnectOnBoot, c.ConnectOnBoot, "connect_on_boot", from)
	take(s, &s.Mode, c.Mode, "mode", from)
	take(s, &s.Rules.SplitTunnel, c.SplitTunnel, "split_tunnel", from)
	take(s, &s.Rules.Exit, c.Exit, "exit", from)
	take(s, &s.Rules.Rules, c.AddressRules, "routing_rules", from)
	take(s, &s.Rules.Apps, c.Apps, "apps", from)
	take(s, &s.KillSwitch, c.KillSwitch, "kill_switch", from)
	take(s, &s.AllowLocalNetwork, c.AllowLocalNetwork, "allow_local_network", from)
	take(s, &s.DNSUpstreams, c.DNSUpstreams, "dns.upstream", from)
	take(s, &s.RedialInterval, c.RedialInterval, "link_redial_interval_ms", from)
	take(s, &s.SuspendIdleLinks, c.SuspendIdleLinks, "suspend_idle_links", from)
	if len(c.Transports) > 0 {
		s.Transports = c.Transports
	}
	for name, l := range c.Links {
		now := s.Links[name]
		if l.WakeupLimit != nil {
			now.WakeupLimit, s.Sources["transports."+name+".wakeup_limit_seconds"] = l.WakeupLimit, from
		}
		if l.IdleCheck != nil {
			now.IdleCheck, s.Sources["transports."+name+".idle_check"] = l.IdleCheck, from
		}
		s.Links[name] = now
	}
}

func take[T any](s *Settings, to *T, chosen *T, key string, from Source) {
	if chosen != nil {
		*to, s.Sources[key] = *chosen, from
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
	switch {
	case m != ModeTunnel && m != ModeLAN:
		return Choices{}, ErrUnknownMode
	case m == ModeTunnel && rules.Exit(last.Rules, last.Presets) == "":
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

// PickApps picks the apps that use the tunnel; none is every app.
func PickApps(names []string) (Choices, error) {
	if slices.ContainsFunc(names, func(name string) bool { return !netmap.IsApp(name) }) {
		return Choices{}, ErrBadApp
	}
	return Choices{Apps: &names}, nil
}
