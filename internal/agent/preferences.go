package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"path/filepath"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

// PreferencesFile, in the data directory, is what the member chose on this device
// (docs/design/configuration.md "preferences.pb"), written only by the service.
const PreferencesFile = "preferences.pb"

const preferencesLimit = 64 << 10

// DeviceSettings are a device's choices: config.json's mode and device.defaults,
// and the member's over them.
type DeviceSettings struct {
	// ConnectOnBoot: PRD D5, off unless the node's owner or the member turns it on.
	ConnectOnBoot bool
	// Rules are docs/design/routing.md "Routing rules and DNS".
	Rules      rules.Local
	Transports transportChoices
	// KillSwitch and AllowLocalNetwork are docs/design/security.md "Kill switch".
	KillSwitch, AllowLocalNetwork bool
	// RouteScope is what a device takes into the tunnel: everything (mode
	// tunnel) or the other nodes' overlay addresses alone (mode lan), where
	// the rules, chains and split tunnel don't apply, the kill switch is kept but
	// not applied, and there is no IPv6 leak guard.
	RouteScope routetable.RouteScope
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
	s.Rules.Exit = p.GetExit()
	if stored := p.GetTransportChoices(); len(stored) > 0 {
		s.Transports = transportChoices{}
		for relay, c := range stored {
			if id, err := netmap.ParseNodeID(relay); err == nil {
				s.Transports[id] = TransportChoice{Off: c.GetOff(), Order: c.GetOrder()}
			}
		}
	}
	if p.KillSwitch != nil {
		s.KillSwitch = p.GetKillSwitch()
	}
	if p.AllowLocalNetwork != nil {
		s.AllowLocalNetwork = p.GetAllowLocalNetwork()
	}
	if p.RouteScope != nil {
		// As above: a value from a newer binary takes everything.
		s.RouteScope = routetable.RouteScopeTunnel
		if p.GetRouteScope() == preferencesv1.RouteScope_ROUTE_SCOPE_LAN {
			s.RouteScope = routetable.RouteScopeLAN
		}
	}
	if p.AddressRules != nil {
		s.Rules.Rules = addressRules(p)
	}
	return s
}

var addressActions = map[netmap.Action]preferencesv1.AddressAction{
	netmap.Direct: preferencesv1.AddressAction_ADDRESS_ACTION_DIRECT,
	rules.ToExit:  preferencesv1.AddressAction_ADDRESS_ACTION_TUNNEL,
	netmap.Block:  preferencesv1.AddressAction_ADDRESS_ACTION_BLOCK,
}

// addressRules are the member's own; an action from a newer binary blocks.
func addressRules(p *preferencesv1.Preferences) []netmap.Rule {
	var out []netmap.Rule
	for _, r := range p.GetAddressRules().GetRules() {
		prefix, err := netip.ParsePrefix(r.GetPrefix())
		if err != nil {
			continue
		}
		rule := netmap.Rule{Match: netmap.Match{Kind: netmap.MatchCIDR, Prefix: prefix}, Action: netmap.Block}
		for a, stored := range addressActions {
			if stored == r.GetAction() {
				rule.Action = a
			}
		}
		out = append(out, rule)
	}
	return out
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
	// ErrNoExit: the space sends the device's internet traffic nowhere, so there is
	// nothing to take all of it to.
	ErrNoExit           = errors.New("agent: the space has no way out to the internet for this device")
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
// layout (an exit node's device, the OS routing table) failed and is retried.
var ErrSplitTunnelIncomplete = errors.New("agent: split tunnel enforced, but laying out the rest of it failed")
