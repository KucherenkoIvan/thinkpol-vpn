package folder

import (
	"errors"
	"fmt"
	"io/fs"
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
// "preferences.pb").
type Choices struct {
	dir string
	mu  sync.Mutex
	// stored is the file as it was decoded.
	stored *preferencesv1.Preferences
}

// Choices are those of a machine without a space too. It makes the data directory if there
// is none.
func (f Folder) Choices() (*Choices, error) {
	d, err := MakeDir(f.Data)
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	return readChoices(d)
}

// readChoices refuses a file it can't read or decode: read as no choices, it
// could turn the kill switch off.
func readChoices(d *Dir) (*Choices, error) {
	c := &Choices{dir: d.path, stored: &preferencesv1.Preferences{}}
	data, _, err := d.Read(PreferencesFile, preferencesLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	err = proto.Unmarshal(data, c.stored)
	if err == nil && len(data) == 0 {
		err = errors.New("empty, and the service writes none so")
	}
	if err != nil {
		return nil, &ConfigError{fmt.Errorf("%s: %w; remove it (every choice is then at its default)", filepath.Join(d.path, PreferencesFile), err)}
	}
	return c, nil
}

// Change stores the choices that are in change, and changes nothing on an error. It edits the
// message as it was decoded, so what a newer binary wrote stays in the file.
func (c *Choices) Change(change domain.Choices) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	next := proto.CloneOf(c.stored)
	edit(next, change)
	data, err := proto.Marshal(next)
	if err != nil {
		return err
	}
	if len(data) > preferencesLimit {
		return errors.New("more than the preferences hold")
	}
	d, err := OpenDir(c.dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if err := d.Write(PreferencesFile, data); err != nil {
		return err
	}
	c.stored = next
	return nil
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
			stored := &preferencesv1.AddressRule{Action: addressActions[r.Action]}
			if r.Match.Kind == netmap.MatchDomainSuffix {
				stored.Name = r.Match.Value
			} else {
				stored.Prefix = r.Match.Prefix.String()
			}
			p.AddressRules.Rules = append(p.AddressRules.Rules, stored)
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
	p := c.stored // replaced, never changed
	c.mu.Unlock()
	out := domain.Choices{ConnectOnBoot: p.ConnectOnBoot, Exit: p.Exit, KillSwitch: p.KillSwitch, AllowLocalNetwork: p.AllowLocalNetwork}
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
			match, err := netmap.ParseMatch("cidr:" + r.GetPrefix())
			if r.GetName() != "" {
				match, err = netmap.ParseMatch("domain-suffix:" + r.GetName())
			}
			if err == nil {
				own = append(own, netmap.Rule{Match: match, Action: known(addressActions, r.GetAction(), netmap.Block)})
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
