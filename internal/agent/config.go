package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/KucherenkoIvan/go-kernel/config"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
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

// Config is what `thinkpol up` runs with. Without a config.json: the flags,
// then the environment, then the node file (ApplyNodeFile), then the
// defaults; the flag: and help: tags are the flags (config.BindFlags), so
// a setting is named in one place, but for -mode and -log-level, which are
// config.json's flags (BindConfigFlags) under the same names and have no
// flag: tag here. With a config.json, FileConfig's keys set these fields
// (FileConfig.applyTo, by hand), and a setting's variable and flag are
// refused (ApplySettings). The key: tag marks a setting, as against how
// the node is located and run: it names the config.json key, or the
// transport option (transports.<name>.options.<key>), that takes its
// place, which only that refusal reads, to say what to use; a test checks
// each names a real one. A field with no key: tag is read with or without
// a config.json.
type Config struct {
	// StateDir holds the node's keys and its map (see LoadState).
	StateDir string `env:"THINKPOL_STATE_DIR" flag:"state" help:"state directory: node.key, space.pub and map.bin"`
	// MapFile is the map's path; empty means map.bin in StateDir.
	MapFile string `env:"THINKPOL_MAP" flag:"map" help:"the map file, if not map.bin in the state directory"`
	// Mode is the node's own: the map's node kind never picks it (PRD
	// A4: a node forwards nothing unless its operator runs it as a
	// server).
	Mode Mode `key:"mode" env:"THINKPOL_MODE" default:"device"`
	// Isolation is a server's: namespaces gives its space's worker
	// namespaces of its own; container takes the container the server
	// runs in as its one space's isolation, needing no SYS_ADMIN
	// (docs/design/server-agent.md "Container mode").
	Isolation supervisor.Isolation `key:"server.isolation" env:"THINKPOL_ISOLATION" default:"namespaces" flag:"isolation" help:"without a config.json: a server's: namespaces (each space's worker in namespaces of its own) or container (the container is the one space's isolation; no SYS_ADMIN)"`
	// LogLevel is debug, info, warn or error. Logs go to stderr and an
	// in-memory ring, never to a file (PRD S2).
	LogLevel string `key:"log_level" env:"THINKPOL_LOG_LEVEL" default:"info"`
	// Interface names the overlay TUN; empty is the platform's default
	// (tun.DefaultName).
	Interface string `key:"interface_name" env:"THINKPOL_INTERFACE" flag:"interface" help:"without a config.json: the overlay TUN's name; empty: the platform's default"`
	// LinkMTU is the MTU of the network under the node's links, capping
	// what the map says of each (dataplane.EngineConfig.LinkMTU); 0 for
	// none.
	LinkMTU int `key:"transports.udp.options.max_send_mtu" env:"THINKPOL_LINK_MTU" flag:"link-mtu" help:"without a config.json: MTU of the network under the links, in IPv6 terms (an IPv4 path MTU plus 20); caps what this node sends; 0: the transports' defaults (1460 udp, 1500 stream)"`
	// MapPoll is how often the map file is checked for a change; SIGHUP
	// checks it at once.
	MapPoll time.Duration `env:"THINKPOL_MAP_POLL" default:"5s" flag:"map-poll" help:"how often to check the map file for a change; SIGHUP checks at once"`
	// Connect brings a device's data plane up when the node starts;
	// otherwise it waits for the local API's Connect. Not read with
	// Service. A server always serves its spaces.
	Connect bool `env:"THINKPOL_CONNECT" default:"true" flag:"connect" help:"a device connects when it starts; otherwise it waits for thinkpol connect (not read with -service)"`
	// Service is set by the service's definition: the device keeps its
	// connect choice for the boot (ConnectRecord), and the device's
	// connect-on-boot (DeviceFile, a member's toggle) decides the boot's
	// first start. It needs the local API, without which nothing could
	// change the choice.
	Service bool `env:"THINKPOL_SERVICE" flag:"service" help:"run as the host's service: the device's connect-on-boot decides a boot's first start, a later start in the same boot comes back as the device was left"`
	// APISocket is the local API's Unix socket, in a directory of its own;
	// empty serves no local API.
	APISocket string `env:"THINKPOL_API_SOCKET" flag:"api-socket" help:"the local API's socket, in a directory of its own; empty: no local API"`
	// APIGroup is the group (a name or a gid) whose members may use the
	// local API besides root; if no such group exists, only root may.
	APIGroup string `env:"THINKPOL_API_GROUP" default:"thinkpol" flag:"api-group" help:"the group whose members may use the local API besides root"`
	// DNS runs the node's resolver (docs/design/routing.md "DNS is routing"): a
	// device's answers its overlay names and resolves the rest by its
	// rules, and the OS resolves through it while the device is
	// connected; an exit's is the resolver devices ask through the
	// tunnel.
	DNS bool `key:"dns.enabled" env:"THINKPOL_DNS" default:"true" flag:"dns" help:"without a config.json: run the node's resolver: a device's OS resolves through it while connected, an exit's serves devices through the tunnel"`
	// DNSUpstream is what the node's resolver asks, comma-separated IPs
	// (port 53) or IP:ports: a device's domestic resolver, an exit's
	// upstream. Empty: a device asks what the OS used, an exit the
	// public resolvers (Quad9, then Cloudflare).
	DNSUpstream string `key:"dns.upstream" env:"THINKPOL_DNS_UPSTREAM" flag:"dns-upstream" help:"without a config.json: what the resolver asks, IPs or IP:ports, comma-separated: a device's domestic resolver, an exit's upstream; empty: a device asks what the OS used, an exit the public resolvers (Quad9, then Cloudflare)"`
	// EgressAllowed are prefixes (comma-separated) an exit's spaces may
	// reach although they are private or provider networks, which egress
	// otherwise refuses (supervisor.Options.EgressAllowed): a network that
	// is this node's internet.
	EgressAllowed string `key:"server.egress.private_prefixes" env:"THINKPOL_EGRESS_ALLOWED" flag:"egress-allowed" help:"without a config.json: comma-separated private prefixes an exit's spaces may still reach"`
	// KillSwitch and AllowLAN are a device's kill switch toggles until a
	// member sets them through the local API (DeviceFile); their defaults
	// (PRD D4: off).
	KillSwitch bool `key:"device.defaults.kill_switch" env:"THINKPOL_KILL_SWITCH" flag:"kill-switch" help:"without a config.json: a device's kill switch until a member sets it (thinkpol kill-switch): nothing but the entries leaves while the tunnel is down"`
	AllowLAN   bool `key:"device.defaults.allow_lan" env:"THINKPOL_ALLOW_LAN" flag:"allow-lan" help:"without a config.json: whether a device's kill switch lets the LAN out, until a member sets it (thinkpol allow-lan)"`
	// RouteScope is what a device takes into the tunnel: everything
	// (routetable.RouteScopeAll, the default) or the other nodes' overlay
	// addresses alone (routetable.RouteScopeOverlay), where the rules,
	// chains and rule preset don't apply and there is no kill switch or
	// IPv6 leak guard. A server, and a kill switch set here, refuse
	// overlay.
	RouteScope routetable.RouteScope `key:"mode" env:"THINKPOL_ROUTES" default:"all" flag:"routes" help:"without a config.json: a device's routes into the tunnel: all (everything but what its rules send direct), or overlay (the other nodes' overlay addresses alone, beside another VPN; no rules, kill switch or IPv6 guard)"`
	// FailClosedAfterCrash keeps the kill switch's rules in place after a
	// crash under the "everything" and "all but domestic" presets with the
	// toggle off (PRD D4, "Crash posture"); false is the opt-out.
	FailClosedAfterCrash bool `key:"device.fail_closed_after_crash" env:"THINKPOL_FAIL_CLOSED_AFTER_CRASH" default:"true" flag:"fail-closed-after-crash" help:"without a config.json: under the everything and all-but-domestic presets, a device whose agent dies connected lets nothing but the entries out until it connects again, kill switch off or on"`
	// RedialOnLoss, RedialLossThreshold (a percentage), RedialMinWait and
	// RedialMaxPerHour are the loss rule of the links this node dials
	// (path.LossRedial; docs/design/path-liveness.md "Loss").
	RedialOnLoss        bool          `key:"transports.reality.redial" env:"THINKPOL_REDIAL_ON_LOSS" default:"true" flag:"redial-on-loss" help:"without a config.json: a dialed reality link whose outer TCP connection keeps resending moves to a fresh connection if that resends clearly less; false still measures and shows the share"`
	RedialLossThreshold float64       `key:"transports.reality.options.loss_threshold_percent" env:"THINKPOL_REDIAL_LOSS_THRESHOLD" default:"4" flag:"redial-loss-threshold" help:"without a config.json: the percentage of bytes resent, over two windows in a row, that makes a link lossy; 0.5 to 50"`
	RedialMinWait       time.Duration `key:"transports.reality.redial.min_wait" env:"THINKPOL_REDIAL_MIN_WAIT" default:"2m" flag:"redial-min-wait" help:"without a config.json: the wait after a loss-driven redial, 10s to 1h; doubled per try in a row whose fresh connection was no better, and an hour after three"`
	RedialMaxPerHour    int           `key:"transports.reality.redial.max_attempts_h" env:"THINKPOL_REDIAL_MAX_PER_HOUR" default:"4" flag:"redial-max-per-hour" help:"without a config.json: the most loss-driven redials a link starts in any hour; 1 to 60"`
	// ConnectTimeout bounds each TCP connect of a reality dial; one that
	// times out is retried on a fresh socket within the dial's own
	// timeout (path.DefaultDialTimeout).
	ConnectTimeout time.Duration `key:"transports.reality.options.connect_timeout" env:"THINKPOL_CONNECT_TIMEOUT" default:"2s" flag:"connect-timeout" help:"without a config.json: how long one TCP connect of a reality dial may take before a fresh socket tries again, within the dial's 6s; 500ms to under 6s"`
	// NotSentLowat bounds what a reality link's TCP connection holds not
	// yet sent (reality.Options.NotSentLowat).
	NotSentLowat NotSentLowat `key:"transports.reality.options.unsent_limit_bytes" env:"THINKPOL_NOTSENT_LOWAT" default:"auto" flag:"notsent-lowat" help:"without a config.json: the most bytes a reality link's TCP connection holds not yet sent (TCP_NOTSENT_LOWAT), so packets queued behind a burst wait in the link's queue rather than the kernel's: auto (a quarter of each link's measured bandwidth-delay product, 16 KiB to 4 MiB), 4096 to 4194304 bytes, or 0 for the kernel's default"`
	// TransportOptions are config.json's transports.<name>.options by
	// transport, each passed unread to its transport's Configure
	// (TransportOptions.Options; ApplySettings checked them); nil without
	// a config.json.
	TransportOptions map[string]json.RawMessage
	// SettingsFile is the operator's file the settings come from,
	// ConfigFile or NodeFile (ApplySettings), named in the advice the node
	// logs; empty is NodeFile.
	SettingsFile string
}

// LossRedial is the configuration's loss rule for the path layer.
func (c Config) LossRedial() path.LossRedial {
	return path.LossRedial{Off: !c.RedialOnLoss, Threshold: c.RedialLossThreshold / 100, MinWait: c.RedialMinWait, MaxPerHour: c.RedialMaxPerHour}
}

// EgressAllowedPrefixes parses EgressAllowed.
func (c Config) EgressAllowedPrefixes() ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(c.EgressAllowed, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		p, err := parseEgressPrefix(f)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// parseEgressPrefix reads one prefix an exit may still reach, masked.
func parseEgressPrefix(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil || p.Addr().Zone() != "" || p.Addr().Is4In6() {
		return netip.Prefix{}, fmt.Errorf("egress allowed %q: want IPv4 or IPv6 prefixes like 203.0.113.0/24", s)
	}
	return p.Masked(), nil
}

// LoadConfig reads the configuration from the environment and the default:
// tags. Unlike go-kernel's usual setup it reads no .env files: the node's
// own file is NodeFile, which ApplyNodeFile reads once the flags are
// parsed, since -state says where it is. It doesn't validate, and
// StateDir and APISocket stay empty when unset: their defaults vary by OS
// (DefaultStateDir, DefaultAPISocket), which a tag can't.
//
// A value that doesn't parse (THINKPOL_LINK_MTU=abc) is a *ConfigError,
// as Validate's are.
func LoadConfig() (Config, error) {
	c, err := config.LoadWith[Config](config.WithoutEnvFiles(), config.DeferValidate())
	if err != nil {
		return Config{}, &ConfigError{err}
	}
	return *c, nil
}

// oldConnectOnBootVariable is what service definitions set before
// connect-on-boot moved to DeviceFile.
const oldConnectOnBootVariable = "THINKPOL_CONNECT_ON_BOOT"

// CheckEnvironment refuses, as a *ConfigError, an environment only an
// older service definition sets: such a definition runs `up` without
// -service, and -connect's default would connect at every start, a
// member's disconnect undone by the next restart (PRD D5).
func CheckEnvironment() error {
	if _, ok := os.LookupEnv(oldConnectOnBootVariable); ok {
		return &ConfigError{fmt.Errorf("%s is set: the service's definition is older than this binary; run thinkpol service install to replace it (connect-on-boot is now thinkpol connect-on-boot on|off)", oldConnectOnBootVariable)}
	}
	return nil
}

// ApplyOSDefaults fills what the environment left unset (LoadConfig) with
// this OS's defaults: a config tag can't vary by OS. A variable set empty
// stays empty.
func ApplyOSDefaults(cfg *Config) {
	if _, ok := os.LookupEnv("THINKPOL_STATE_DIR"); !ok {
		cfg.StateDir = DefaultStateDir
	}
	if _, ok := os.LookupEnv("THINKPOL_API_SOCKET"); !ok {
		cfg.APISocket = DefaultAPISocket()
	}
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

// Validate rejects a configuration `thinkpol up` can't run with, as a
// *ConfigError. It is go-kernel config's validation hook (config.Validate).
func (c Config) Validate() error {
	var errs []error
	if c.StateDir == "" {
		errs = append(errs, errors.New("no state directory"))
	}
	errs = append(errs, checkMode(c.Mode), checkIsolation(c.Isolation, c.Mode))
	if _, err := ParseLevel(c.LogLevel); err != nil {
		errs = append(errs, err)
	}
	if c.Interface != "" {
		errs = append(errs, checkInterfaceName(c.Interface))
	}
	errs = append(errs, checkLinkMTU(c.LinkMTU))
	if c.Service && c.APISocket == "" {
		errs = append(errs, errors.New("the service keeps the device's connect choice, which only the local API changes: set an API socket"))
	}
	if c.Mode == ModeDevice && !c.Connect && c.APISocket == "" {
		errs = append(errs, errors.New("a device that starts disconnected needs the local API to connect: set an API socket"))
	}
	if c.APISocket != "" && !filepath.IsAbs(c.APISocket) {
		errs = append(errs, fmt.Errorf("API socket %q: want an absolute path", c.APISocket))
	}
	if _, err := c.EgressAllowedPrefixes(); err != nil {
		errs = append(errs, err)
	}
	if _, err := ParseUpstreams(c.DNSUpstream); err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, checkMapPoll(c.MapPoll))
	errs = append(errs, checkRedialLossThreshold(c.RedialLossThreshold), checkRedialMinWait(c.RedialMinWait),
		checkRedialMaxPerHour(c.RedialMaxPerHour), checkConnectTimeout(c.ConnectTimeout), checkNotSentLowat(c.NotSentLowat))
	errs = append(errs, checkRouteScope(c.RouteScope))
	if c.RouteScope == routetable.RouteScopeOverlay && c.Mode == ModeServer {
		errs = append(errs, fmt.Errorf("routes %q: a device's setting; a server routes nothing into a TUN of its own", c.RouteScope))
	}
	if c.RouteScope == routetable.RouteScopeOverlay && c.KillSwitch {
		errs = append(errs, fmt.Errorf("kill switch on with routes %q: it would refuse everything outside the overlay, which this device leaves to the system's routing", c.RouteScope))
	}
	if err := errors.Join(errs...); err != nil {
		return &ConfigError{err}
	}
	return nil
}

// checkIsolation: container isolation is a server's only (a device runs no
// worker). Empty is the default (a Config built in code; the supervisor
// takes it as namespaces).
func checkIsolation(i supervisor.Isolation, m Mode) error {
	if i == "" {
		return nil
	}
	if _, err := supervisor.ParseIsolation(string(i)); err != nil {
		return err
	}
	if i == supervisor.IsolationContainer && m != ModeServer {
		return fmt.Errorf("isolation %q is a server's: set mode %s, or leave isolation out", i, ModeServer)
	}
	return nil
}

func checkMode(m Mode) error {
	switch m {
	case ModeDevice, ModeServer:
		return nil
	case "auto":
		return fmt.Errorf("mode %q is gone: want %s or %s (a server sets mode %s)", m, ModeDevice, ModeServer, ModeServer)
	}
	return fmt.Errorf("mode %q: want %s or %s", m, ModeDevice, ModeServer)
}

func checkRouteScope(r routetable.RouteScope) error {
	switch r {
	case routetable.RouteScopeAll, routetable.RouteScopeOverlay:
		return nil
	}
	return fmt.Errorf("routes %q: want %s or %s", r, routetable.RouteScopeAll, routetable.RouteScopeOverlay)
}

// checkLinkMTU: below dataplane.MinLinkMTU an unshaped udp link leaves
// the overlay less than its minimum.
func checkLinkMTU(mtu int) error {
	if mtu != 0 && (mtu < dataplane.MinLinkMTU || mtu > 65535) {
		return fmt.Errorf("link MTU %d: want %d to 65535, or 0 for the transports' defaults", mtu, dataplane.MinLinkMTU)
	}
	return nil
}

func checkRedialLossThreshold(pct float64) error {
	if !(pct >= 0.5 && pct <= 50) {
		return fmt.Errorf("redial loss threshold %v: want 0.5 to 50 (percent)", pct)
	}
	return nil
}

// checkRedialMinWait: past an hour, the doubled waits would pass the
// hour's pause that follows three no-better tries.
func checkRedialMinWait(d time.Duration) error {
	if d < 10*time.Second || d > time.Hour {
		return fmt.Errorf("redial min wait %v: want 10s to 1h", d)
	}
	return nil
}

func checkRedialMaxPerHour(n int) error {
	if n < 1 || n > 60 {
		return fmt.Errorf("redial max per hour %d: want 1 to 60", n)
	}
	return nil
}

// checkConnectTimeout: a connect bound at or past the dial's own timeout
// would never retry.
func checkConnectTimeout(d time.Duration) error {
	if d < 500*time.Millisecond || d >= path.DefaultDialTimeout {
		return fmt.Errorf("connect timeout %v: want 500ms to under %v", d, path.DefaultDialTimeout)
	}
	return nil
}

// NotSentLowat is the node's notsent_lowat: NotSentLowatAuto, a number
// of bytes in decimal, or 0 for the kernel's default.
type NotSentLowat string

// NotSentLowatAuto, the default, sets each reality link's bound from the
// path layer's view of the link (reality.NotSentFor).
const NotSentLowatAuto NotSentLowat = "auto"

// Bound is n as reality.Options takes it: auto (NotSentAuto), or bytes
// (NotSentLowat, 0 for the kernel's default); meaningful once
// checkNotSentLowat passed it.
func (n NotSentLowat) Bound() (bytes int, auto bool) {
	if n == NotSentLowatAuto {
		return 0, true
	}
	b, _ := strconv.Atoi(string(n))
	return b, false
}

// checkNotSentLowat: below a few segments every write waits on the
// kernel; past 4 MiB the bound holds seconds at the rates it is for.
func checkNotSentLowat(n NotSentLowat) error {
	if n == NotSentLowatAuto {
		return nil
	}
	// Digits only, no leading zero: at most 7 of them for 4194304.
	digits := len(n) > 0 && len(n) <= 7 && strings.Trim(string(n), "0123456789") == "" && (n == "0" || n[0] != '0')
	if b, _ := n.Bound(); !digits || b != 0 && (b < reality.MinNotSentLowat || b > reality.MaxNotSentLowat) {
		return fmt.Errorf("notsent lowat %q: want auto, %d to %d bytes, or 0 for the kernel's default", string(n), reality.MinNotSentLowat, reality.MaxNotSentLowat)
	}
	return nil
}

func checkMapPoll(d time.Duration) error {
	if d < 100*time.Millisecond {
		return fmt.Errorf("map poll interval %v: want at least 100ms", d)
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

// ParseUpstreams reads DNS upstreams: comma-separated IPs (port 53) or
// IP:ports.
func ParseUpstreams(s string) ([]netip.AddrPort, error) {
	var out []netip.AddrPort
	for f := range strings.SplitSeq(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if a, err := netip.ParseAddr(f); err == nil && a.Zone() == "" {
			out = append(out, netip.AddrPortFrom(a.Unmap(), dns.Port))
			continue
		}
		ap, err := netip.ParseAddrPort(f)
		if err != nil || ap.Port() == 0 || ap.Addr().Zone() != "" {
			return nil, fmt.Errorf("DNS upstream %q: want an IP or IP:port", f)
		}
		out = append(out, netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()))
	}
	return out, nil
}
