package rules

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

type Preset uint8

const (
	PresetSpace Preset = iota
	PresetEverything
	// PresetAllButDomestic is PresetEverything with the presets' domestic GeoIP
	// list also kept out of the tunnel.
	PresetAllButDomestic
)

var presetNames = [...]string{PresetSpace: "space", PresetEverything: "everything", PresetAllButDomestic: "all-but-domestic"}

func (p Preset) String() string {
	if int(p) < len(presetNames) {
		return presetNames[p]
	}
	return fmt.Sprintf("Preset(%d)", uint8(p))
}

func ParsePreset(s string) (Preset, error) {
	if i := slices.Index(presetNames[:], s); i >= 0 {
		return Preset(i), nil
	}
	return 0, fmt.Errorf("rules: preset %q: want one of %s", s, strings.Join(presetNames[:], ", "))
}

// ErrPresetUnavailable: the map's preset settings can't build the preset.
var ErrPresetUnavailable = errors.New("rules: preset unavailable in this space")

// PresetRules fails closed on a preset the settings can't build, never
// towards the space's rules, which may send more around the tunnel than the
// device asked for. Those rules come with ErrPresetUnavailable.
func PresetRules(p Preset, space []netmap.Rule, s netmap.RulePresets) ([]netmap.Rule, error) {
	local := netmap.Rule{Match: netmap.Match{Kind: netmap.MatchLocal}, Action: netmap.Direct}
	tunnel := netmap.Rule{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.ToChain(s.Chain)}
	closed := []netmap.Rule{local, {Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.Block}}
	switch {
	case p == PresetSpace:
		return slices.Clone(space), nil
	case p != PresetEverything && p != PresetAllButDomestic:
		return closed, fmt.Errorf("%w: unknown preset %v", ErrPresetUnavailable, p)
	case s.Chain == "":
		return closed, fmt.Errorf("%w: %v: no chain", ErrPresetUnavailable, p)
	case p == PresetAllButDomestic && s.Domestic == "":
		return []netmap.Rule{local, tunnel}, fmt.Errorf("%w: %v: no domestic list", ErrPresetUnavailable, p)
	case p == PresetEverything:
		return []netmap.Rule{local, tunnel}, nil
	}
	domestic := netmap.Rule{Match: netmap.Match{Kind: netmap.MatchGeoIP, Value: s.Domestic}, Action: netmap.Direct}
	return []netmap.Rule{local, domestic, tunnel}, nil
}

// Local is a device's own choice of rules, kept in a local file, never in the
// map. Rules go ahead of the preset's.
type Local struct {
	Preset Preset
	Rules  []netmap.Rule
}

const MaxLocalRules = 1024

func (l Local) MarshalText() ([]byte, error) {
	var b bytes.Buffer
	if int(l.Preset) >= len(presetNames) {
		return nil, fmt.Errorf("rules: unknown preset %v", l.Preset)
	}
	if l.Preset != PresetSpace {
		fmt.Fprintf(&b, "preset %s\n", l.Preset)
	}
	for _, r := range l.Rules {
		if err := r.Check(); err != nil {
			return nil, err
		}
		fmt.Fprintln(&b, r)
	}
	return b.Bytes(), nil
}

func (l *Local) UnmarshalText(text []byte) error {
	var out Local
	sawPreset := false
	sc := bufio.NewScanner(bytes.NewReader(text))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if name, ok := strings.CutPrefix(line, "preset "); ok {
			p, err := ParsePreset(strings.TrimSpace(name))
			if err != nil {
				return fmt.Errorf("line %d: %w", n, err)
			}
			if sawPreset {
				return fmt.Errorf("line %d: a second preset", n)
			}
			out.Preset, sawPreset = p, true
			continue
		}
		r, err := netmap.ParseRule(line)
		if err != nil {
			return fmt.Errorf("line %d: %w", n, err)
		}
		if len(out.Rules) == MaxLocalRules {
			return fmt.Errorf("line %d: more than %d rules", n, MaxLocalRules)
		}
		out.Rules = append(out.Rules, r)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("rules: %w", err)
	}
	*l = out
	return nil
}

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
// it returns PresetRules' fail-closed rules and ErrPresetUnavailable.
func Effective(space []netmap.Rule, presets netmap.RulePresets, l Local) ([]Entry, error) {
	var entries []Entry
	for i, r := range l.Rules {
		entries = append(entries, Entry{Rule: r, Origin: OriginLocal, Index: i})
	}
	origin := OriginPreset
	if l.Preset == PresetSpace {
		origin = OriginSpace
	}
	base, err := PresetRules(l.Preset, space, presets)
	for i, r := range base {
		entries = append(entries, Entry{Rule: r, Origin: origin, Index: i})
	}
	return entries, err
}
