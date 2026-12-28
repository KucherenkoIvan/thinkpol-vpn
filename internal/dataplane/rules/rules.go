package rules

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// SplitTunnel is the base of a device's rules: the space's own, or a preset built
// from the map's settings.
type SplitTunnel uint8

const (
	SplitTunnelSpace SplitTunnel = iota
	// SplitTunnelOff takes everything but the local ranges into the tunnel.
	SplitTunnelOff
	// SplitTunnelDomesticDirect is SplitTunnelOff with the presets' domestic GeoIP
	// list also kept out of the tunnel.
	SplitTunnelDomesticDirect
)

var splitTunnelNames = [...]string{SplitTunnelSpace: netmap.SplitTunnelSpace, SplitTunnelOff: netmap.SplitTunnelOff, SplitTunnelDomesticDirect: netmap.SplitTunnelDomesticDirect}

func (p SplitTunnel) String() string {
	if int(p) < len(splitTunnelNames) {
		return splitTunnelNames[p]
	}
	return fmt.Sprintf("SplitTunnel(%d)", uint8(p))
}

func ParseSplitTunnel(s string) (SplitTunnel, error) {
	if i := slices.Index(splitTunnelNames[:], s); i >= 0 {
		return SplitTunnel(i), nil
	}
	return 0, fmt.Errorf("rules: split tunnel %q: want one of %s", s, strings.Join(splitTunnelNames[:], ", "))
}

// ErrSplitTunnelUnavailable: the map's preset settings can't build the preset.
var ErrSplitTunnelUnavailable = errors.New("rules: preset unavailable in this space")

// PresetRules fails closed on a preset the settings can't build, never
// towards the space's rules, which may send more around the tunnel than the
// device asked for. Those rules come with ErrSplitTunnelUnavailable.
func PresetRules(p SplitTunnel, space []netmap.Rule, s netmap.RulePresets) ([]netmap.Rule, error) {
	local := netmap.Rule{Match: netmap.Match{Kind: netmap.MatchLocal}, Action: netmap.Direct}
	tunnel := netmap.Rule{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.ToChain(s.Chain)}
	closed := []netmap.Rule{local, {Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.Block}}
	switch {
	case p == SplitTunnelSpace:
		return slices.Clone(space), nil
	case p != SplitTunnelOff && p != SplitTunnelDomesticDirect:
		return closed, fmt.Errorf("%w: unknown preset %v", ErrSplitTunnelUnavailable, p)
	case s.Chain == "":
		return closed, fmt.Errorf("%w: %v: no chain", ErrSplitTunnelUnavailable, p)
	case p == SplitTunnelDomesticDirect && s.Domestic == "":
		return []netmap.Rule{local, tunnel}, fmt.Errorf("%w: %v: no domestic list", ErrSplitTunnelUnavailable, p)
	case p == SplitTunnelOff:
		return []netmap.Rule{local, tunnel}, nil
	}
	domestic := netmap.Rule{Match: netmap.Match{Kind: netmap.MatchGeoIP, Value: s.Domestic}, Action: netmap.Direct}
	return []netmap.Rule{local, domestic, tunnel}, nil
}

// ToExit, in Local's Rules, is through the device's Exit; without one it blocks.
var ToExit = netmap.ToChain("")

// Exit is the chain that carries what no other rule names, under the base rules
// (the space's or a preset's): their default rule's, else the presets', else "".
func Exit(base []netmap.Rule, s netmap.RulePresets) string {
	for _, r := range base {
		if r.Match.Kind == netmap.MatchDefault && r.Action.Kind == netmap.ActionChain {
			return r.Action.Chain
		}
	}
	return s.Chain
}

// Local is a device's own choice of rules, never in the map. Rules go
// ahead of the split tunnel's.
type Local struct {
	SplitTunnel SplitTunnel
	// Exit is the chain picked in place of the usual one; empty for none.
	Exit  string
	Rules []netmap.Rule
	// LocalNetwork are the subnets allow_local_network sends direct, ahead of every rule.
	LocalNetwork []netip.Prefix
	// Apps are the only ones that use the tunnel, by package name; none is every app.
	// Android alone has them.
	Apps []string
}

// WithExit puts the exit a device picked in place of the usual one, in the default
// rule and the presets. One the map doesn't offer changes nothing.
func WithExit(space []netmap.Rule, presets netmap.RulePresets, exit string) ([]netmap.Rule, netmap.RulePresets) {
	if !slices.Contains(presets.Exits, exit) {
		return space, presets
	}
	presets.Chain = exit
	space = slices.Clone(space)
	for i, r := range space {
		if r.Match.Kind == netmap.MatchDefault && r.Action.Kind == netmap.ActionChain {
			space[i].Action.Chain = exit
		}
	}
	return space, presets
}

const MaxLocalRules = 1024

type Origin uint8

const (
	OriginLocal  Origin = iota + 1
	OriginSpace         // the space's default rules, from the map
	OriginPreset        // built from the map's preset settings
)

func (o Origin) String() string {
	switch o {
	case OriginLocal:
		return "local"
	case OriginSpace:
		return "space"
	case OriginPreset:
		return "preset"
	}
	return fmt.Sprintf("Origin(%d)", uint8(o))
}

type Entry struct {
	Rule   netmap.Rule
	Origin Origin
	Index  int
}

// Effective is a device's rule list in order. For a preset the map can't build
// it returns PresetRules' fail-closed rules and ErrSplitTunnelUnavailable.
func Effective(space []netmap.Rule, presets netmap.RulePresets, l Local) ([]Entry, error) {
	base, err := PresetRules(l.SplitTunnel, space, presets)
	if len(base) == 0 { // everything is direct, and one rule alone would block the rest
		if len(l.Rules) == 0 {
			return nil, err
		}
		base = []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.Direct}}
	}
	exit := netmap.ToChain(Exit(base, presets)) // Compile blocks one without a name
	var entries []Entry
	for i, r := range l.Rules {
		if r.Action == ToExit {
			r.Action = exit
		}
		entries = append(entries, Entry{Rule: r, Origin: OriginLocal, Index: i})
	}
	origin := OriginPreset
	if l.SplitTunnel == SplitTunnelSpace {
		origin = OriginSpace
	}
	for i, r := range base {
		entries = append(entries, Entry{Rule: r, Origin: origin, Index: i})
	}
	var lan []Entry
	for _, p := range l.LocalNetwork {
		// No Origin: a prefix's direct rule is never skipped, so never reported.
		lan = append(lan, Entry{Rule: netmap.Rule{Match: netmap.Match{Kind: netmap.MatchCIDR, Prefix: p}, Action: netmap.Direct}})
	}
	return append(lan, entries...), err
}
