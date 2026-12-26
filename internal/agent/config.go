package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"runtime"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

type Mode string

const (
	// ModeDevice runs one space's engine in-process, on the node's own TUN
	// and sockets.
	ModeDevice Mode = "device"
	// ModeServer runs a supervisor that owns the public listeners and one
	// sandboxed worker per space (docs/design/server-agent.md "Server agent").
	ModeServer Mode = "server"
)

// Config is how the node is located and run (the fields with flag: and help:
// tags, bound by config.BindFlags) and its settings, which ApplySettings
// carries over from FileConfig, the one place they are named, bounded and
// defaulted.
type Config struct {
	ConfigPath string `flag:"config" help:"the operator's settings, config.json"`
	DataDir    string `flag:"data" help:"the data directory: space/ (node.key, space.pub, map.bin, a server's seeds/), preferences.pb and crash-trace"`
	CacheDir   string `flag:"cache" help:"a device's cache, fetched again when it is gone; a server keeps none"`
	MapFile    string `flag:"map" help:"the map file, if not space/map.bin in the data directory"`
	NoConfig   bool   `flag:"no-config" help:"run on the built-in defaults (mode tunnel, both transports) with no config.json; refused if there is one"`
	// Connect is not read with Service, or on a server, which always serves
	// its spaces.
	Connect bool `flag:"connect" help:"a device connects when it starts; otherwise it waits for thinkpol connect (not read with -service)"`
	// Service: the device keeps its connect choice for the boot
	// (ConnectRecord), and its connect-on-boot (DeviceSettings) decides the
	// boot's first start.
	Service   bool   `flag:"service" help:"run as the host's service: the device's connect-on-boot decides a boot's first start, a later start in the same boot comes back as the device was left"`
	APISocket string `flag:"api-socket" help:"the local API's socket, in a directory of its own (on Windows, its pipe); empty: no local API"`
	// APIGroup is a name or a gid (on Windows a local group's name); if no such
	// group exists, only root (on Windows an administrator) may use
	// the local API.
	APIGroup string `flag:"api-group" help:"the group whose members may use the local API besides root (on Windows, administrators)"`

	// Mode is the node's own: the map's node kind never picks it (PRD A4: a
	// node forwards nothing unless its operator runs it as a server).
	// config.json's tunnel and network are ModeDevice, told apart by
	// RouteScope.
	Mode Mode
	// Isolation is a server's: supervisor gives each worker namespaces of its
	// own; container takes the container the server runs in as its one space's
	// isolation, needing no SYS_ADMIN (docs/design/server-agent.md "Container
	// mode").
	Isolation supervisor.Isolation
	// Logs go to stderr and an in-memory ring, never to a file (PRD S2).
	LogLevel string
	// Interface empty is the platform's default (tun.DefaultName).
	Interface string
	// DNS runs the node's resolver (docs/design/routing.md "DNS is routing"):
	// a device's OS resolves through it while connected; an exit's is what
	// devices ask through the tunnel.
	DNS bool
	// DNSUpstreams empty: a device asks what the OS used, an exit the public
	// resolvers (Quad9, then Cloudflare).
	DNSUpstreams []netip.AddrPort
	// EgressAllowed are prefixes an exit's spaces may reach although egress
	// otherwise refuses them as private or provider networks: a network that
	// is this node's internet.
	EgressAllowed []netip.Prefix
	// EgressInterface is what an exit's members leave by; empty is the default
	// route's (supervisor.Options.EgressInterface).
	EgressInterface string
	// Defaults are a device's choices until a member makes their own through the
	// local API (PreferencesFile).
	Defaults DeviceSettings
	// RouteScope is what a device takes into the tunnel: everything (mode
	// tunnel) or the other nodes' overlay addresses alone (mode network),
	// where the rules, chains and split tunnel don't apply and there is no kill
	// switch or IPv6 leak guard.
	RouteScope routetable.RouteScope
	// FailClosedAfterCrash keeps the kill switch's rules in place after a
	// crash with split tunnel "off" or "domestic-direct" even with
	// the toggle off (PRD D4, "Crash posture").
	FailClosedAfterCrash bool
	// LinkOptions are each transport's transports.<name>.redial, wakeup_limit_seconds and
	// idle_check (docs/design/link-health.md "Configuration").
	LinkOptions map[string]path.LinkOptions
	// TransportOptions are each transport's options, passed unread to its
	// Configure; ApplySettings checked them.
	TransportOptions map[string]json.RawMessage
	// Programs are the paths of the transports that are programs of their own.
	Programs map[string]string
	// Allowed are the transports and roles config.json lists.
	Allowed Allowed
	// builtin: there is no config.json, and the machine is in no space yet, so
	// it runs on the defaults until joining one writes it.
	builtin bool
}

func DefaultConfig() Config {
	return Config{ConfigPath: DefaultConfigPath, DataDir: DefaultDataDir, CacheDir: DefaultCacheDir, Connect: true, APISocket: DefaultAPISocket(), APIGroup: "thinkpol"}
}

// ConfigError is a configuration `thinkpol up` can't run with. The command
// exits with EX_CONFIG (78).
type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return e.Err.Error() }
func (e *ConfigError) Unwrap() error { return e.Err }

func parseEgressPrefix(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil || p.Addr().Zone() != "" || p.Addr().Is4In6() {
		return netip.Prefix{}, fmt.Errorf("egress allowed %q: want an IPv4 or IPv6 prefix like 203.0.113.0/24", s)
	}
	return p.Masked(), nil
}

// DefaultAPISocket is a pipe on Windows, under a prefix where only administrators
// may create one, so no one else can take its name while the agent is down.
// On macOS not under /var/run, which is group-writable (root:daemon 0775) and
// so fails the API's parent check, and not under /var, a symlink:
// /private/var/db is root's alone all the way up. Not inside netcfg.StateDir
// either, which is 0700: the API group couldn't reach the socket.
func DefaultAPISocket() string {
	switch runtime.GOOS {
	case "windows":
		return `\\.\pipe\ProtectedPrefix\Administrators\thinkpol\api`
	case "darwin":
		return "/private/var/db/thinkpol-api/api.sock"
	}
	return "/run/thinkpol-api/api.sock"
}

func (c Config) MapPath() string {
	if c.MapFile != "" {
		return c.MapFile
	}
	return filepath.Join(c.spaceDir(), MapFileName)
}

func (c Config) spaceDir() string { return filepath.Join(c.DataDir, SpaceDir) }
func (c Config) seedDir() string  { return filepath.Join(c.spaceDir(), SeedDir) }
func (c Config) blobDir() string  { return filepath.Join(c.CacheDir, BlobDir) }

// Validate checks how a node is located and run; the settings are checked in
// ApplySettings.
func (c Config) Validate() error {
	var errs []error
	if c.DataDir == "" || c.CacheDir == "" {
		errs = append(errs, errors.New("no data or cache directory"))
	}
	if c.Mode != ModeDevice && c.Mode != ModeServer {
		errs = append(errs, fmt.Errorf("mode %q: want %s or %s", c.Mode, ModeDevice, ModeServer))
	}
	if c.Service && c.APISocket == "" {
		errs = append(errs, errors.New("the service keeps the device's connect choice, which only the local API changes: set an API socket"))
	}
	if c.Mode == ModeDevice && !c.Connect && c.APISocket == "" {
		errs = append(errs, errors.New("a device that starts disconnected needs the local API to connect: set an API socket"))
	}
	if c.APISocket != "" && !filepath.IsAbs(c.APISocket) {
		errs = append(errs, fmt.Errorf("API socket %q: want an absolute path", c.APISocket))
	}
	if err := errors.Join(errs...); err != nil {
		return &ConfigError{err}
	}
	return nil
}

// checkInterfaceName accepts what Linux takes as a link name.
func checkInterfaceName(name string) error {
	if name == "" || len(name) > 15 || name == "." || name == ".." {
		return fmt.Errorf("interface name %q: want 1 to 15 characters", name)
	}
	for _, r := range name {
		if r <= ' ' || r == '/' || r == ':' || r > '~' {
			return fmt.Errorf("interface name %q: only printable ASCII without '/', ':' or spaces", name)
		}
	}
	return nil
}

func parseUpstream(s string) (netip.AddrPort, error) {
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		return netip.AddrPortFrom(a.Unmap(), dns.Port), nil
	}
	ap, err := netip.ParseAddrPort(s)
	if err != nil || ap.Port() == 0 || ap.Addr().Zone() != "" {
		return netip.AddrPort{}, fmt.Errorf("DNS upstream %q: want an IP or IP:port", s)
	}
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()), nil
}
