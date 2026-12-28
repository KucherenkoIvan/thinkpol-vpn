package agent

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"reflect"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
)

// ConfigFile is the node's owner's (docs/design/configuration.md "config.json"),
// written by hand, by `thinkpol config init` or by `thinkpol plugin`, never by the
// agent.
const ConfigFile = "config.json"

const configFileLimit = 64 << 10

// FileConfig is ConfigFile's keys. Its tags are the one place each key is
// named, typed, bounded and defaulted, and its flag is generated from them
// (configKeys), so the file, the flags and the defaults can't drift:
//
//   - json: the key; the flag is the key path in kebab-case
//     (transports.reality.redial.min_wait: -transports.reality.redial.min-wait).
//     omitzero: a value with no default, or an entry or a section that may
//     be left out, which `config init` then leaves out: up refuses it empty.
//   - default: the built-in default, as a flag would give it; every key has
//     one, empty where the default is "none" or the platform's; none at all
//     where it is the transport's own (Transport.DefaultTiming).
//   - enum: the values a string takes. min, max: a number's or a
//     duration's bounds. check: a named check of a string or of each list
//     entry (interface, upstream, prefix, rule).
//   - grant: the list flag that lists the entry (a switch): a pointer,
//     nil when neither the file nor that flag lists it. On the map of
//     transports, every entry's: the names are the build's. Listing one is the
//     permission to use it; only the list flags grant.
//   - flag: "-" for a key without one.
//
// A list flag is comma-separated. A transport's options object is the
// plugin's (Transport.Configure): core checks the file down to it and
// passes it on unread; its flag takes a JSON object whose keys override
// the file's, key by key.
type FileConfig struct {
	Mode                 string           `json:"mode,omitzero" enum:"tunnel,lan" default:"" help:"tunnel (everything into the tunnel but what the rules send direct) or lan (only what goes to the space's nodes, beside the host's other routes), until a member picks one; config.json has it or isolation; with -no-config, tunnel unless given"`
	Isolation            string           `json:"isolation,omitzero" enum:"supervisor,container" default:"" help:"the node runs closed off and only serves, without a mode: in a container that isolates its one space (container), or in namespaces per space (supervisor; needs SYS_ADMIN)"`
	InterfaceName        string           `json:"interface_name,omitzero" check:"interface" default:"" help:"the overlay TUN's name; left out: the platform's"`
	LogLevel             string           `json:"log_level" enum:"debug,info,warn,error" default:"info" help:"debug, info, warn or error; logs go to stderr only"`
	LinkRedialIntervalMS int              `json:"link_redial_interval_ms" min:"0" max:"3600000" default:"0" help:"the least time between two dials of one endpoint of a node, whether the first failed or its link died later, 0 to 3600000 milliseconds; with a large one a node whose links died stays without one until it is over"`
	SuspendIdleLinks     bool             `json:"suspend_idle_links" default:"false" help:"a device closes a link that carried nothing for 3 minutes, and the next packet opens it again and waits for that; until then nothing reaches the device; no effect on a link that the map has a word of its own for, nor on a node that runs closed off, lets others in or traffic out, or relays"`
	DNS                  DNSConfig        `json:"dns"`
	FailClosedAfterCrash bool             `json:"fail_closed_after_crash" default:"true" help:"with split tunnel off or domestic-direct, a node whose agent dies connected lets nothing but traffic to the entry nodes out until it connects again; with split tunnel space only the kill switch does that; holds nothing in mode lan"`
	Defaults             MemberDefaults   `json:"defaults"`
	Ingress              *SwitchConfig    `json:"ingress,omitzero" grant:"allow"`
	Relay                *SwitchConfig    `json:"relay,omitzero" grant:"allow"`
	Egress               *EgressConfig    `json:"egress,omitzero" grant:"allow"`
	Transports           TransportsConfig `json:"transports" grant:"transports"`
}

type DNSConfig struct {
	Enabled  bool     `json:"enabled" default:"true" help:"run the node's resolver: in mode tunnel the OS resolves through it, in mode lan the space's names; an exit node answers the space's members with it"`
	Upstream []string `json:"upstream,omitzero" check:"upstream" default:"" help:"the domestic resolvers, IPs or IP:ports; empty: what the OS used; refused with isolation (egress.dns-upstream)"`
}

// MemberDefaults are each used until a member sets the preference.
type MemberDefaults struct {
	ConnectOnBoot     bool     `json:"connect_on_boot" default:"false" help:"connect-on-boot until a member sets it"`
	SplitTunnel       string   `json:"split_tunnel" enum:"space,off,domestic-direct" default:"space" help:"space, off or domestic-direct, until a member sets it"`
	RoutingRules      []string `json:"routing_rules,omitzero" check:"rule" default:"" help:"the member's own rules ahead of the space's, each 'match -> action'"`
	KillSwitch        bool     `json:"kill_switch" default:"false" help:"the kill switch until a member sets it; not applied in mode lan"`
	AllowLocalNetwork bool     `json:"allow_local_network" default:"false" help:"whether the local network (the private subnets the machine is on) goes direct, past the kill switch too, until a member sets it"`
}

// SwitchConfig listed lets the map turn the switch on.
type SwitchConfig struct{}

type EgressConfig struct {
	Interface       string   `json:"interface,omitzero" check:"interface" default:"" help:"the interface members' internet traffic and the exit node's DNS questions leave by, such as a VPN provider's; while it is missing or down they have no internet; left out: the default route's"`
	PrivatePrefixes []string `json:"private_prefixes,omitzero" check:"prefix" default:"" help:"private prefixes the exit node may still reach"`
	DNSUpstream     []string `json:"dns_upstream,omitzero" check:"upstream" default:"" help:"the exit node's resolvers, IPs or IP:ports; empty: the public resolvers"`
}

// TransportsConfig is by the names the build has (transportNames), and by the
// owner's own for a plugin.
type TransportsConfig map[string]*TransportConfig

// list adds name's entry, at its defaults, unless it is there.
func (c *TransportsConfig) list(name string) *TransportConfig {
	if *c == nil {
		*c = TransportsConfig{}
	}
	if (*c)[name] == nil {
		(*c)[name] = newTransportConfig(name)
	}
	return (*c)[name]
}

func (c TransportsConfig) listed() map[string]json.RawMessage {
	options := map[string]json.RawMessage{}
	for name, t := range c {
		options[name] = t.Options
	}
	return options
}

func newTransportConfig(name string) *TransportConfig {
	c := newEntry(reflect.TypeFor[*TransportConfig]()).Interface().(*TransportConfig)
	c.WakeupLimitSeconds = -1 // a program says its own timings once it runs
	if t, ok := buildTransports().Get(name); ok {
		d := t.DefaultTiming()
		c.WakeupLimitSeconds, c.IdleCheck = int(d.WakeupLimit/time.Second), IdleCheck{d.IdleCheckMin, d.IdleCheckMax}
	}
	return c
}

// TransportConfig's redial is path.LossRedial, for a transport that reports a
// link degraded: of the built-in ones, reality.
type TransportConfig struct {
	// Program makes the entry a plugin of the owner's, and has no flag:
	// what thinkpol runs is the file's alone to say.
	Program string `json:"program,omitzero" flag:"-" check:"program" default:""`
	Redial  Redial `json:"redial" default:"on" help:"off, or on: a link its transport reports degraded redials its endpoint within the limits below"`
	// These two are its transport.Timing: the defaults are the transport's.
	WakeupLimitSeconds int             `json:"wakeup_limit_seconds" min:"0" max:"30" help:"how much longer than usual an answer may take before the link counts as dead, 0 to 30 seconds; the same at both ends of a link"`
	IdleCheck          IdleCheck       `json:"idle_check"`
	Options            json.RawMessage `json:"options" default:"{}" help:"the transport's own options (its package's doc), a JSON object over the file's, key by key"`
}

// IdleCheck's min isn't above its max (FileConfig.check).
type IdleCheck struct {
	Min time.Duration `json:"min" min:"5s" max:"10m0s" help:"the shortest wait before an idle link is checked, 5s to 10m"`
	Max time.Duration `json:"max" min:"5s" max:"10m0s" help:"the longest wait before an idle link is checked, 5s to 10m"`
}

func (c IdleCheck) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Min string `json:"min"`
		Max string `json:"max"`
	}{c.Min.String(), c.Max.String()})
}

// Redial is "off" or an object of its limits. In a flag, -<key> takes off or
// on, and a limit's flag turns it on.
type Redial struct {
	Off          bool          `json:"-"`
	MinWait      time.Duration `json:"min_wait" min:"10s" max:"1h" default:"2m" help:"the least time between two redials, 10s to 1h"`
	MaxAttemptsH int           `json:"max_attempts_h" min:"1" max:"60" default:"4" help:"the most redials started in any hour, 1 to 60"`
}

func (r Redial) MarshalJSON() ([]byte, error) {
	if r.Off {
		return []byte(`"off"`), nil
	}
	return json.Marshal(struct {
		MinWait      string `json:"min_wait"`
		MaxAttemptsH int    `json:"max_attempts_h"`
	}{r.MinWait.String(), r.MaxAttemptsH})
}

// readConfigFile returns false when there is no file, or no directory for it.
func readConfigFile(path string) ([]byte, bool, error) {
	d, err := folder.OpenDir(filepath.Dir(path))
	if err == nil {
		defer func() { _ = d.Close() }()
		var data []byte
		if data, _, err = d.Read(filepath.Base(path), configFileLimit); err == nil {
			return data, true, nil
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return nil, false, err
}
