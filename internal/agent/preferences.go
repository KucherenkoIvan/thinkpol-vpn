package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

// PreferencesFile, in the data directory, is what the member chose on this device
// (docs/design/configuration.md "preferences.pb"), written only by the service.
const PreferencesFile = "preferences.pb"

const preferencesLimit = 64 << 10

// DeviceSettings are a device's choices: config.json's device.defaults, and the
// member's over them.
type DeviceSettings struct {
	// ConnectOnBoot: PRD D5, off unless the operator or the member turns it on.
	ConnectOnBoot bool
	// Rules are docs/design/routing.md "Routing rules and DNS".
	Rules rules.Local
	// Transports go first on the links to a relay, by its node id in hex.
	Transports map[string]string
	// KillSwitch and AllowLAN are docs/design/security.md "Kill switch".
	KillSwitch, AllowLAN bool
}

var splitTunnels = map[rules.SplitTunnel]preferencesv1.SplitTunnel{
	rules.SplitTunnelSpace:          preferencesv1.SplitTunnel_SPLIT_TUNNEL_SPACE,
	rules.SplitTunnelOff:            preferencesv1.SplitTunnel_SPLIT_TUNNEL_OFF,
	rules.SplitTunnelDomesticDirect: preferencesv1.SplitTunnel_SPLIT_TUNNEL_DOMESTIC_DIRECT,
}

func (s DeviceSettings) with(p *preferencesv1.Preferences) DeviceSettings {
	if p.ConnectOnBoot != nil {
		s.ConnectOnBoot = p.GetConnectOnBoot()
	}
	if p.SplitTunnel != nil {
		// A value from a newer binary sends nothing around the tunnel.
		s.Rules.SplitTunnel = rules.SplitTunnelOff
		for v, stored := range splitTunnels {
			if stored == p.GetSplitTunnel() {
				s.Rules.SplitTunnel = v
			}
		}
	}
	s.Rules.Exit, s.Transports = p.GetExit(), p.GetTransports()
	if p.KillSwitch != nil {
		s.KillSwitch = p.GetKillSwitch()
	}
	if p.AllowLan != nil {
		s.AllowLAN = p.GetAllowLan()
	}
	return s
}

// readPreferences refuses a file it can't read or decode: read as no choices, it
// could turn the kill switch off.
func readPreferences(d *trustedDir) (*preferencesv1.Preferences, error) {
	p := &preferencesv1.Preferences{}
	data, _, err := d.read(PreferencesFile, preferencesLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	err = proto.Unmarshal(data, p)
	if err == nil && len(data) == 0 {
		err = errors.New("empty, and the service writes none so")
	}
	if err != nil {
		return nil, &ConfigError{fmt.Errorf("%s: %w; remove it (every choice is then at its default)", filepath.Join(d.path, PreferencesFile), err)}
	}
	return p, nil
}

// settings are what the device runs with.
func (n *Node) settings() DeviceSettings {
	n.settingsMu.Lock()
	defer n.settingsMu.Unlock()
	return n.cfg.Defaults.with(n.preferences)
}

// setPreference edits the message as it was decoded, so what a newer binary wrote
// stays in the file. It changes nothing on an error. The caller holds settingsMu.
func (n *Node) setPreference(set func(*preferencesv1.Preferences)) error {
	next := proto.CloneOf(n.preferences)
	set(next)
	data, err := proto.Marshal(next)
	if err != nil {
		return err
	}
	d, err := openTrustedDir(n.cfg.DataDir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if err := d.write(PreferencesFile, data); err != nil {
		return err
	}
	n.preferences = next
	return nil
}

var (
	ErrUnknownExit      = errors.New("agent: the space offers this device no such exit")
	ErrUnknownTransport = errors.New("agent: the space has no such transport to this node")
	// ErrFallbackOnly is a transport the space keeps for when the others fail.
	ErrFallbackOnly = errors.New("agent: the space keeps this transport for when the others fail")
)

var ErrUnknownSplitTunnel = errors.New("agent: no such split tunnel")

// ErrSplitTunnelUnavailable is a split tunnel the space's map can't build (no
// chain, or no domestic list): the choice is kept and enforced failing closed.
var ErrSplitTunnelUnavailable = rules.ErrSplitTunnelUnavailable

// ErrSplitTunnelNotEnforced is a choice whose layout failed before the router took
// it: the router keeps the one it had until a retry lays the new one out.
var ErrSplitTunnelNotEnforced = errors.New("agent: split tunnel stored, but not enforced yet")

// ErrSplitTunnelIncomplete is a choice the router enforces, the rest of whose
// layout (an exit's device, the OS routing table) failed and is retried.
var ErrSplitTunnelIncomplete = errors.New("agent: split tunnel enforced, but laying out the rest of it failed")
