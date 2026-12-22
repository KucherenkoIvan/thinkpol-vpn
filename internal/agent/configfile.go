package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
)

// ConfigFile is the operator's (docs/design/config-revision.md "config.json"),
// written by hand or by `thinkpol config init`, never by the agent.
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
//     one, empty where the default is "none" or the platform's.
//   - enum: the values a string takes. min, max: a number's or a
//     duration's bounds. check: a named check of a string or of each list
//     entry (interface, upstream, prefix, rule).
//   - grant: the list flag that lists the entry (a transport, a server
//     role): a pointer, nil when neither the file nor that flag lists it.
//     Listing it is the permission to use it; only the list flags grant.
//
// A list flag is comma-separated. A transport's options object is the
// plugin's (Transport.Configure): core checks the file down to it and
// passes it on unread; its flag takes a JSON object whose keys override
// the file's, key by key.
type FileConfig struct {
	Mode          string           `json:"mode" enum:"tunnel,network,server" default:"" help:"tunnel (everything into the tunnel but what the rules send direct), network (only the space's network, beside the host's other routes) or server; required in config.json; with -no-config, tunnel unless given"`
	InterfaceName string           `json:"interface_name,omitzero" check:"interface" default:"" help:"the overlay TUN's name; left out: the platform's"`
	LogLevel      string           `json:"log_level" enum:"debug,info,warn,error" default:"info" help:"debug, info, warn or error; logs go to stderr only"`
	DNS           DNSConfig        `json:"dns"`
	Device        DeviceConfig     `json:"device,omitzero"`
	Server        ServerConfig     `json:"server,omitzero"`
	Links         LinksConfig      `json:"links"`
	Transports    TransportsConfig `json:"transports"`
}

type DNSConfig struct {
	Enabled  bool     `json:"enabled" default:"true" help:"run the node's resolver: in tunnel mode the OS resolves through it, in network mode the space's names; an exit serves devices with it"`
	Upstream []string `json:"upstream,omitzero" check:"upstream" default:"" help:"a device's domestic resolvers, IPs or IP:ports; empty: what the OS used; refused on a server (server.egress.dns-upstream)"`
}

type DeviceConfig struct {
	FailClosedAfterCrash bool           `json:"fail_closed_after_crash" default:"true" help:"a device whose agent dies connected lets nothing but the entries out until it connects again; holds nothing in network mode"`
	Defaults             DeviceDefaults `json:"defaults"`
}

// DeviceDefaults are each used until a member sets the preference. Only
// kill_switch and allow_lan act yet; the rest are only checked.
type DeviceDefaults struct {
	ConnectOnBoot bool     `json:"connect_on_boot" default:"false" help:"a device's connect-on-boot until a member sets it"`
	SplitTunnel   string   `json:"split_tunnel" enum:"space,off,domestic-direct" default:"space" help:"space, off or domestic-direct, until a member sets it"`
	RoutingRules  []string `json:"routing_rules,omitzero" check:"rule" default:"" help:"a device's own rules ahead of the space's, each 'match -> action'"`
	KillSwitch    bool     `json:"kill_switch" default:"false" help:"a device's kill switch until a member sets it; refused in network mode"`
	AllowLAN      bool     `json:"allow_lan" default:"false" help:"whether the kill switch lets the LAN out, until a member sets it"`
	Failover      string   `json:"failover,omitzero" enum:"dial,probe,warm" default:"" help:"dial, probe or warm, until a member sets it; left out: links.failover"`
}

type ServerConfig struct {
	Isolation string        `json:"isolation" enum:"supervisor,container" default:"container" help:"container (the container the agent runs in isolates its one space) or supervisor (namespaces per space; needs SYS_ADMIN)"`
	Ingress   *RoleConfig   `json:"ingress,omitzero" grant:"server.roles"`
	Relay     *RoleConfig   `json:"relay,omitzero" grant:"server.roles"`
	Egress    *EgressConfig `json:"egress,omitzero" grant:"server.roles"`
}

type RoleConfig struct{}

type EgressConfig struct {
	PrivatePrefixes []string `json:"private_prefixes,omitzero" check:"prefix" default:"" help:"private prefixes the exit may still reach"`
	DNSUpstream     []string `json:"dns_upstream,omitzero" check:"upstream" default:"" help:"the exit's resolvers, IPs or IP:ports; empty: the public resolvers"`
}

// LinksConfig is checked here but not used yet (docs/design/link-health.md
// "Configuration").
type LinksConfig struct {
	Failover    string      `json:"failover" enum:"dial,probe,warm" default:"dial" help:"dial, probe or warm: what a dialed neighbour keeps beside its carrier"`
	ReturnAfter OffDuration `json:"return_after" min:"0s" max:"24h" default:"2s" help:"how long a link stays on a fallback before the first try back, 0s to 24h, or off"`
}

type TransportsConfig struct {
	Reality *RealityConfig `json:"reality,omitzero" grant:"transports"`
	UDP     *UDPConfig     `json:"udp,omitzero" grant:"transports"`
}

func (c TransportsConfig) listed() map[string]json.RawMessage {
	options := map[string]json.RawMessage{}
	if c.Reality != nil {
		options[reality.Name] = c.Reality.Options
	}
	if c.UDP != nil {
		options["udp"] = c.UDP.Options
	}
	return options
}

// RealityConfig's redial is the node-wide loss rule (path.LossRedial) for now.
type RealityConfig struct {
	Redial           Redial          `json:"redial" default:"on" help:"off, or on: a degraded link redials its endpoint within the limits below"`
	SkipWhenDegraded bool            `json:"skip_when_degraded" default:"false" help:"a degraded link may move to another endpoint"`
	Options          json.RawMessage `json:"options" default:"{}" help:"reality's own options (package reality's doc), a JSON object over the file's, key by key"`
}

// UDPConfig's redial and skip_when_degraded don't act yet.
type UDPConfig struct {
	Redial           Redial          `json:"redial" default:"off" help:"off, or on: a degraded link redials its endpoint within the limits below"`
	SkipWhenDegraded bool            `json:"skip_when_degraded" default:"false" help:"a degraded link may move to another endpoint"`
	Options          json.RawMessage `json:"options" default:"{}" help:"udp's own options (package udp's doc), a JSON object over the file's, key by key"`
}

// Redial is "off" or an object of its limits. In a flag, -<key> takes off or
// on, and a limit's flag turns it on.
type Redial struct {
	Off          bool          `json:"-"`
	MinWait      time.Duration `json:"min_wait" min:"10s" max:"1h" default:"2m" help:"the wait after a redial, 10s to 1h; doubled per failed redial in a row"`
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

type OffDuration struct {
	Off bool
	D   time.Duration
}

func (d OffDuration) String() string {
	if d.Off {
		return "off"
	}
	return d.D.String()
}

func (d OffDuration) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

// readConfigFile returns false when there is no file. Every error but a state
// directory that can't be opened is a *ConfigError.
func readConfigFile(dir string) ([]byte, bool, error) {
	d, err := openTrustedDir(dir)
	if err != nil {
		return nil, false, fmt.Errorf("state directory: %w", err)
	}
	defer func() { _ = d.Close() }()
	data, fi, err := d.read(ConfigFile, false, configFileLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, &ConfigError{err}
	}
	if uid, ok := fileOwner(fi); ok {
		if err := checkConfigFileOwnerMode(filepath.Join(dir, ConfigFile), uid, os.Geteuid(), fi.Mode().Perm()); err != nil {
			return nil, false, &ConfigError{err}
		}
	}
	return data, true, nil
}

// checkConfigFileOwnerMode keeps the operator's settings root's alone. A
// non-root agent (a test) can't read a root file of 0600, so its own uid stands
// in for root.
func checkConfigFileOwnerMode(path string, uid, euid int, perm fs.FileMode) error {
	if uid != euid {
		want := "root's (chown root it)"
		if euid != 0 {
			want = fmt.Sprintf("uid %d's", euid)
		}
		return fmt.Errorf("%s: owned by uid %d: want %s", path, uid, want)
	}
	if perm&0o077 != 0 {
		return fmt.Errorf("%s: mode %04o: want 0600 (chmod 600 it)", path, perm)
	}
	return nil
}
