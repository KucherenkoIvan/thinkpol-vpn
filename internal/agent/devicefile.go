package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// DeviceFile, in the state directory, is the member's toggles on this device
// (docs/design/configuration.md "Device level"), written only by the service.
// One that can't be read or parsed stops the node from starting rather than
// reading as none.
const DeviceFile = "device.json"

// LocalRulesFile is where a device kept its rules before DeviceFile: the first
// start that finds it carries it into DeviceFile and removes it.
const LocalRulesFile = "rules.local"

const deviceFileLimit = 256 << 10

type DeviceSettings struct {
	// ConnectOnBoot: PRD D5, off unless the member turns it on.
	ConnectOnBoot bool
	// Rules are docs/design/routing.md "Routing rules and DNS".
	Rules rules.Local
	// KillSwitch and AllowLAN are nil until a member set them:
	// Config.KillSwitch and Config.AllowLAN hold until then.
	KillSwitch, AllowLAN *bool
}

// A key left out is its default. The service writes every key but the kill
// switch's, which it leaves out until a member set them.
type deviceSettingsJSON struct {
	ConnectOnBoot *bool     `json:"connect_on_boot"`
	RulePreset    *string   `json:"rule_preset"`
	Rules         *[]string `json:"rules"`
	KillSwitch    *bool     `json:"kill_switch,omitempty"`
	AllowLAN      *bool     `json:"allow_lan,omitempty"`
}

func parseDeviceSettings(data []byte) (DeviceSettings, error) {
	var j deviceSettingsJSON
	var s DeviceSettings
	if err := decodeSettings(data, &j); err != nil {
		return s, err
	}
	if j.ConnectOnBoot != nil {
		s.ConnectOnBoot = *j.ConnectOnBoot
	}
	s.KillSwitch, s.AllowLAN = j.KillSwitch, j.AllowLAN
	if j.RulePreset != nil {
		p, err := rules.ParsePreset(*j.RulePreset)
		if err != nil {
			return s, fmt.Errorf("key %q: %w", "rule_preset", err)
		}
		s.Rules.Preset = p
	}
	if j.Rules != nil {
		if len(*j.Rules) > rules.MaxLocalRules {
			return s, fmt.Errorf("key %q: more than %d rules", "rules", rules.MaxLocalRules)
		}
		for i, line := range *j.Rules {
			r, err := netmap.ParseRule(line)
			if err != nil {
				return s, fmt.Errorf("key %q, rule %d: %w", "rules", i+1, err)
			}
			s.Rules.Rules = append(s.Rules.Rules, r)
		}
	}
	return s, nil
}

func (s DeviceSettings) marshal() ([]byte, error) {
	preset := s.Rules.Preset.String()
	if _, err := rules.ParsePreset(preset); err != nil {
		return nil, err
	}
	own := make([]string, 0, len(s.Rules.Rules))
	for _, r := range s.Rules.Rules {
		if err := r.Check(); err != nil {
			return nil, err
		}
		own = append(own, r.String())
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	// A rule reads "match -> action": keep its ">" as is.
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(deviceSettingsJSON{ConnectOnBoot: &s.ConnectOnBoot, RulePreset: &preset, Rules: &own, KillSwitch: s.KillSwitch, AllowLAN: s.AllowLAN}); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

var ErrUnknownPreset = errors.New("agent: no such rule preset")

// ErrPresetUnavailable is a preset the space's map can't build (no chain,
// or no domestic list): the choice is kept and enforced failing closed.
var ErrPresetUnavailable = rules.ErrPresetUnavailable

// ErrPresetNotEnforced is a preset whose layout failed before the router took
// it: the router keeps the preset it had until a retry lays the new one out.
var ErrPresetNotEnforced = errors.New("agent: rule preset stored, but not enforced yet")

// ErrPresetIncomplete is a preset the router enforces, the rest of whose layout
// (an exit's device, the OS routing table) failed and is retried.
var ErrPresetIncomplete = errors.New("agent: rule preset enforced, but laying out the rest of it failed")

func parseLocalRules(text []byte) (rules.Local, error) {
	var l rules.Local
	err := l.UnmarshalText(text)
	return l, err
}
