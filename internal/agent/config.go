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

// Mode is how a node runs its data plane.
type Mode string

const (
	// ModeDevice, the default, runs one space's engine in-process, on
	// the node's own TUN and sockets.
	ModeDevice Mode = "device"
	// ModeServer runs a supervisor that owns the public listeners and one
	// sandboxed worker per space (docs/design/server-agent.md "Server agent").
	ModeServer Mode = "server"
)

// Config is what `thinkpol up` runs with: how the node is located and
// run, whose flags are the flag: and help: tags (config.BindFlags over
// DefaultConfig), and its settings, which ApplySettings carries over from
// FileConfig, the one place they are named, bounded and defaulted.
type Config struct {
	// StateDir holds the node's keys, its map (see LoadState) and its
	// ConfigFile.
	StateDir string `flag:"state" help:"state directory: node.key, space.pub, map.bin and config.json"`
	// MapFile is the map's path; empty means map.bin in StateDir.
	MapFile string `flag:"map" help:"the map file, if not map.bin in the state directory"`
	// NoConfig runs the node on its flags over the built-in defaults
	// (builtinConfig), with no ConfigFile; refused beside one.
	NoConfig bool `flag:"no-config" help:"run on the built-in defaults (mode tunnel, both transports) with no config.json; refused if there is one"`
	// Connect brings a device's data plane up when the node starts;
	// otherwise it waits for the local API's Connect. Not read with
	// Service. A server always serves its spaces.
	Connect bool `flag:"connect" help:"a device connects when it starts; otherwise it waits for thinkpol connect (not read with -service)"`
	// Service is set by the service's definition: the device keeps its
	// connect choice for the boot (ConnectRecord), and the device's
	// connect-on-boot (DeviceFile, a member's toggle) decides the boot's
	// first start. It needs the local API, without which nothing could
	// change the choice.
	Service bool `flag:"service" help:"run as the host's service: the device's connect-on-boot decides a boot's first start, a later start in the same boot comes back as the device was left"`
	// APISocket is the local API's Unix socket, in a directory of its own;
	// empty serves no local API.
	APISocket string `flag:"api-socket" help:"the local API's socket, in a directory of its own; empty: no local API"`
	// APIGroup is the group (a name or a gid) whose members may use the
	// local API besides root; if no such group exists, only root may.
	APIGroup string `flag:"api-group" help:"the group whose members may use the local API besides root"`

	// Mode is the node's own: the map's node kind never picks it (PRD
	// A4: a node forwards nothing unless its operator runs it as a
	// server). config.json's tunnel and network are ModeDevice, told apart
	// by RouteScope.
	Mode Mode
	// Isolation is a server's: supervisor gives its space's worker
	// namespaces of its own; container takes the container the server
	// runs in as its one space's isolation, needing no SYS_ADMIN
	// (docs/design/server-agent.md "Container mode").
	Isolation supervisor.Isolation
	// LogLevel is debug, info, warn or error. Logs go to stderr and an
	// in-memory ring, never to a file (PRD S2).
	LogLevel string
	// Interface names the overlay TUN; empty is the platform's default
	// (tun.DefaultName).
	Interface string
	// DNS runs the node's resolver (docs/design/routing.md "DNS is routing"): a
	// device's answers its overlay names and resolves the rest by its
	// rules, and the OS resolves through it while the device is
	// connected; an exit's is the resolver devices ask through the
	// tunnel.
	DNS bool
	// DNSUpstreams are what the node's resolver asks: a device's domestic
	// resolver, an exit's upstream. Empty: a device asks what the OS used,
	// an exit the public resolvers (Quad9, then Cloudflare).
	DNSUpstreams []netip.AddrPort
	// EgressAllowed are prefixes an exit's spaces may reach although they
	// are private or provider networks, which egress otherwise refuses
	// (supervisor.Options.EgressAllowed): a network that is this node's
	// internet.
	EgressAllowed []netip.Prefix
	// KillSwitch and AllowLAN are a device's kill switch toggles until a
	// member sets them through the local API (DeviceFile).
	KillSwitch, AllowLAN bool
	// RouteScope is what a device takes into the tunnel: everything
	// (routetable.RouteScopeAll, mode tunnel) or the other nodes' overlay
	// addresses alone (routetable.RouteScopeOverlay, mode network), where
	// the rules, chains and rule preset don't apply and there is no kill
	// switch or IPv6 leak guard.
	RouteScope routetable.RouteScope
	// FailClosedAfterCrash keeps the kill switch's rules in place after a
	// crash under the "everything" and "all but domestic" presets with the
	// toggle off (PRD D4, "Crash posture"); false is the opt-out.
	FailClosedAfterCrash bool
	// LossRedial is the loss rule of the links this node dials
	// (docs/design/path-liveness.md "Loss").
	LossRedial path.LossRedial
	// TransportOptions are config.json's transports.<name>.options by
	// transport, each passed unread to its transport's Configure
	// (TransportOptions.Options; ApplySettings checked them).
	TransportOptions map[string]json.RawMessage
}

// DefaultConfig is how a node is located and run unless its flags say
// otherwise, with no settings yet (ApplySettings).
func DefaultConfig() Config {
	return Config{StateDir: DefaultStateDir, Connect: true, APISocket: DefaultAPISocket(), APIGroup: "thinkpol"}
}

// ConfigError is a configuration `thinkpol up` can't run with: the
// operator's file's, or what the flags set. The command exits with
// EX_CONFIG (78).
type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return e.Err.Error() }
func (e *ConfigError) Unwrap() error { return e.Err }

// parseEgressPrefix reads one prefix an exit may still reach, masked.
func parseEgressPrefix(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil || p.Addr().Zone() != "" || p.Addr().Is4In6() {
		return netip.Prefix{}, fmt.Errorf("egress allowed %q: want an IPv4 or IPv6 prefix like 203.0.113.0/24", s)
	}
	return p.Masked(), nil
}

// DefaultAPISocket is where the local API listens by default; empty where
// it has no socket yet (Windows: a named pipe, TP-047). On macOS not under
// /var/run, which is group-writable (root:daemon 0775) and so fails the
// API's parent check, and not under /var, a symlink: /private/var/db is
// root's alone all the way up. Not inside netcfg.StateDir either, which is
// 0700: the API group couldn't reach the socket.
func DefaultAPISocket() string {
	switch runtime.GOOS {
	case "windows":
		return ""
	case "darwin":
		return "/private/var/db/thinkpol-api/api.sock"
	}
	return "/run/thinkpol-api/api.sock"
}

// MapPath is the map file's path.
func (c Config) MapPath() string {
	if c.MapFile != "" {
		return c.MapFile
	}
	return filepath.Join(c.StateDir, MapFileName)
}

// Validate rejects how a node is located and run where `thinkpol up`
// can't, as a *ConfigError. The settings are checked where they are
// resolved (ApplySettings), each error naming its key or flag.
func (c Config) Validate() error {
	var errs []error
	if c.StateDir == "" {
		errs = append(errs, errors.New("no state directory"))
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

// checkInterfaceName accepts what Linux takes as a link name: 1 to 15
// bytes, no '/', ':' or whitespace.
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

// parseUpstream reads one DNS upstream, an IP (port 53) or an IP:port.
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
