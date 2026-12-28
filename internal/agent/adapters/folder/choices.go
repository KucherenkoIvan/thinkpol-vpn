package folder

import (
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"path/filepath"
	"sync"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

const preferencesLimit = 64 << 10

// Choices keeps what the member chose on this device (docs/design/configuration.md
// "preferences.pb"): for the device in the data directory, for the active space in its own.
type Choices struct {
	folder Folder
	mu     sync.Mutex
	// device and space are the files as they were decoded. A space without a file has what
	// the device's has for it, from when the device was in one space.
	device, space *preferencesv1.Preferences
}

// Choices are those of a machine without a space too. It makes the data directory if there
// is none.
func (f Folder) Choices() (*Choices, error) {
	d, err := MakeDir(f.Data)
	if err != nil {
		return nil, err
	}
	_ = d.Close()
	return f.readChoices()
}

func (f Folder) readChoices() (*Choices, error) {
	c := &Choices{folder: f}
	var err error
	if c.device, err = readPreferences(f.Data); err != nil {
		return nil, err
	}
	if c.space, err = readPreferences(f.space()); err != nil {
		return nil, err
	}
	if c.device == nil {
		c.device = &preferencesv1.Preferences{}
	}
	if c.space == nil {
		c.space = proto.CloneOf(c.device)
		c.space.KillSwitch, c.space.AllowLocalNetwork, c.space.ConnectOnBoot = nil, nil, nil
	}
	return c, nil
}

// readPreferences is nil where there are none. It refuses a file it can't read or decode:
// read as no choices, it could turn the kill switch off.
func readPreferences(dir string) (*preferencesv1.Preferences, error) {
	d, err := OpenDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	data, _, err := d.Read(PreferencesFile, preferencesLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p := &preferencesv1.Preferences{}
	err = proto.Unmarshal(data, p)
	if err == nil && len(data) == 0 {
		err = errors.New("empty, and the service writes none so")
	}
	if err != nil {
		return nil, &ConfigError{fmt.Errorf("%s: %w; remove it (every choice is then at its default)", filepath.Join(dir, PreferencesFile), err)}
	}
	return p, nil
}

func writePreferences(dir string, p *preferencesv1.Preferences) error {
	data, err := proto.Marshal(p)
	if err != nil {
		return err
	}
	switch path := filepath.Join(dir, PreferencesFile); {
	case len(data) > preferencesLimit:
		return errors.New("more than the preferences hold")
	case len(data) == 0:
		return remove(path)
	default:
		return write(path, data)
	}
}

// Change stores the choices that are in change, and changes nothing on an error, but that one
// for the device and its space at once may change the space's alone. It edits the message as
// it was decoded, so what a newer binary wrote stays in the file.
func (c *Choices) Change(change domain.Choices) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	device := domain.Choices{KillSwitch: change.KillSwitch, AllowLocalNetwork: change.AllowLocalNetwork, ConnectOnBoot: change.ConnectOnBoot}
	change.KillSwitch, change.AllowLocalNetwork, change.ConnectOnBoot = nil, nil, nil
	for _, file := range []struct {
		dir    string
		stored **preferencesv1.Preferences
		change domain.Choices
	}{{c.folder.space(), &c.space, change}, {c.folder.Data, &c.device, device}} {
		next := proto.CloneOf(*file.stored)
		edit(next, file.change)
		if proto.Equal(next, *file.stored) {
			continue
		}
		if err := writePreferences(file.dir, next); err != nil {
			return err
		}
		*file.stored = next
	}
	return nil
}

// separateChoices gives the active space its own file, before another one is active.
func (f Folder) separateChoices() error {
	c, err := f.readChoices()
	if err != nil {
		return err
	}
	if err := writePreferences(f.space(), c.space); err != nil {
		return err
	}
	return f.stripChoices()
}

// stripChoices leaves the device's own in its file.
func (f Folder) stripChoices() error {
	p, err := readPreferences(f.Data)
	if err != nil || p == nil {
		return err
	}
	return writePreferences(f.Data, &preferencesv1.Preferences{KillSwitch: p.KillSwitch, AllowLocalNetwork: p.AllowLocalNetwork, ConnectOnBoot: p.ConnectOnBoot})
}

var splitTunnels = map[rules.SplitTunnel]preferencesv1.SplitTunnel{
	rules.SplitTunnelSpace:          preferencesv1.SplitTunnel_SPLIT_TUNNEL_SPACE,
	rules.SplitTunnelOff:            preferencesv1.SplitTunnel_SPLIT_TUNNEL_OFF,
	rules.SplitTunnelDomesticDirect: preferencesv1.SplitTunnel_SPLIT_TUNNEL_DOMESTIC_DIRECT,
}

var addressActions = map[netmap.Action]preferencesv1.AddressAction{
	netmap.Direct: preferencesv1.AddressAction_ADDRESS_ACTION_DIRECT,
	rules.ToExit:  preferencesv1.AddressAction_ADDRESS_ACTION_TUNNEL,
	netmap.Block:  preferencesv1.AddressAction_ADDRESS_ACTION_BLOCK,
}

func edit(p *preferencesv1.Preferences, c domain.Choices) {
	if c.ConnectOnBoot != nil {
		p.ConnectOnBoot = c.ConnectOnBoot
	}
	if c.KillSwitch != nil {
		p.KillSwitch = c.KillSwitch
	}
	if c.AllowLocalNetwork != nil {
		p.AllowLocalNetwork = c.AllowLocalNetwork
	}
	if c.Mode != nil {
		p.Mode = preferencesv1.RouteScope_ROUTE_SCOPE_LAN.Enum()
		if *c.Mode == domain.ModeTunnel {
			p.Mode = preferencesv1.RouteScope_ROUTE_SCOPE_TUNNEL.Enum()
		}
	}
	if c.SplitTunnel != nil {
		p.SplitTunnel = splitTunnels[*c.SplitTunnel].Enum()
	}
	if c.Exit != nil {
		p.Exit = c.Exit
	}
	if c.AddressRules != nil {
		p.AddressRules = &preferencesv1.AddressRules{}
		for _, r := range *c.AddressRules {
			p.AddressRules.Rules = append(p.AddressRules.Rules, &preferencesv1.AddressRule{Prefix: r.Match.Prefix.String(), Action: addressActions[r.Action]})
		}
	}
	if c.Apps != nil {
		p.Apps = &preferencesv1.Apps{Names: *c.Apps}
	}
	for entry, t := range c.Transports {
		if !t.Off && len(t.Order) == 0 {
			delete(p.TransportChoices, entry.String())
			continue
		}
		if p.TransportChoices == nil {
			p.TransportChoices = map[string]*preferencesv1.TransportChoice{}
		}
		p.TransportChoices[entry.String()] = &preferencesv1.TransportChoice{Off: t.Off, Order: t.Order}
	}
}

// Get reads what a newer binary chose, and this one doesn't know, as the most closed: nothing
// goes around the tunnel, everything into it, and an address is blocked.
func (c *Choices) Get() domain.Choices {
	c.mu.Lock()
	p, device := c.space, c.device // replaced, never changed
	c.mu.Unlock()
	out := domain.Choices{ConnectOnBoot: device.ConnectOnBoot, Exit: p.Exit, KillSwitch: device.KillSwitch, AllowLocalNetwork: device.AllowLocalNetwork}
	if p.SplitTunnel != nil {
		out.SplitTunnel = new(known(splitTunnels, p.GetSplitTunnel(), rules.SplitTunnelOff))
	}
	if p.Mode != nil {
		out.Mode = new(domain.ModeTunnel)
		if p.GetMode() == preferencesv1.RouteScope_ROUTE_SCOPE_LAN {
			out.Mode = new(domain.ModeLAN)
		}
	}
	if p.AddressRules != nil {
		var own []netmap.Rule
		for _, r := range p.GetAddressRules().GetRules() {
			if prefix, err := netip.ParsePrefix(r.GetPrefix()); err == nil {
				own = append(own, netmap.Rule{Match: netmap.Match{Kind: netmap.MatchCIDR, Prefix: prefix}, Action: known(addressActions, r.GetAction(), netmap.Block)})
			}
		}
		out.AddressRules = &own
	}
	if p.Apps != nil {
		out.Apps = new(p.GetApps().GetNames())
	}
	if stored := p.GetTransportChoices(); len(stored) > 0 {
		out.Transports = domain.TransportChoices{}
		for entry, t := range stored {
			if id, err := netmap.ParseNodeID(entry); err == nil {
				out.Transports[id] = domain.TransportChoice{Off: t.GetOff(), Order: t.GetOrder()}
			}
		}
	}
	return out
}

func known[K, V comparable](values map[K]V, stored V, unknown K) K {
	for k, v := range values {
		if v == stored {
			return k
		}
	}
	return unknown
}
