package agent

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// NodeFile, in the state directory, is the operator's settings for this
// node (docs/design/configuration.md "Node level"): JSON, root's, 0600,
// written by hand or by provisioning, never by the agent. `thinkpol up`
// reads it at start (ApplyNodeFile); a setting given as a flag or in the
// environment wins over it. None is fine: every setting has its default.
const NodeFile = "node.json"

// nodeFileLimit bounds the file.
const nodeFileLimit = 64 << 10

// NodeSettings is NodeFile's keys: the node's operating settings, nothing
// about members or history (PRD S1). Each is a pointer, so a key left out
// is told from one set to its zero value. The flags and variables that
// say where the node's own files are and who may reach them (-state,
// -map, -api-socket, -api-group) or how it is run (-service, -connect)
// are not in it.
type NodeSettings struct {
	Mode          *Mode                 `json:"mode"`
	Isolation     *supervisor.Isolation `json:"isolation"`
	Interface     *string               `json:"interface"`
	LinkMTU       *int                  `json:"link_mtu"`
	LogLevel      *string               `json:"log_level"`
	MapPoll       *string               `json:"map_poll"`
	DNS           *bool                 `json:"dns"`
	DNSUpstream   *[]string             `json:"dns_upstream"`
	EgressAllowed *[]string             `json:"egress_allowed"`
	KillSwitch    *bool                 `json:"kill_switch"`
	AllowLAN      *bool                 `json:"allow_lan"`
	// FailClosedAfterCrash is the crash posture's opt-out (false).
	FailClosedAfterCrash *bool                  `json:"fail_closed_after_crash"`
	RouteScope           *routetable.RouteScope `json:"routes"`
	RedialOnLoss         *bool                  `json:"redial_on_loss"`
	RedialLossThreshold  *float64               `json:"redial_loss_threshold"`
	RedialMinWait        *string                `json:"redial_min_wait"`
	RedialMaxPerHour     *int                   `json:"redial_max_per_hour"`
	ConnectTimeout       *string                `json:"connect_timeout"`
	// NotSentLowat is "auto" or a whole number of bytes (notSentLowat).
	NotSentLowat *json.RawMessage `json:"notsent_lowat"`
}

// notSentLowat reads the node file's notsent_lowat: the string "auto" or
// a whole number of bytes, checked as Config.Validate checks it.
func notSentLowat(raw json.RawMessage) (NotSentLowat, error) {
	var auto string
	if json.Unmarshal(raw, &auto) == nil {
		if NotSentLowat(auto) != NotSentLowatAuto {
			return "", fmt.Errorf("notsent lowat %q: want \"auto\" or a whole number of bytes", auto)
		}
		return NotSentLowatAuto, nil
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return "", fmt.Errorf("notsent lowat %s: want \"auto\" or a whole number of bytes", raw)
	}
	v := NotSentLowat(strconv.Itoa(n))
	return v, checkNotSentLowat(v)
}

// ConfigError is a configuration `thinkpol up` can't run with: the node
// file's, or what the environment and the flags set. The command exits
// with EX_CONFIG (78).
type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return e.Err.Error() }
func (e *ConfigError) Unwrap() error { return e.Err }

// ApplyNodeFile reads NodeFile in cfg.StateDir and takes each setting it
// holds that neither the environment (THINKPOL_*) nor a flag set: flags
// are `up`'s, parsed (config.BindFlags; nil: none given). A missing file
// changes nothing. A file that can't be read, isn't valid JSON, or holds an
// unknown key or a bad value is a *ConfigError naming the file and the key
// or the value, whichever source would have won: the file is the
// operator's, and a mistake in it is never passed over.
func ApplyNodeFile(cfg *Config, flags *flag.FlagSet) error {
	s, err := ReadNodeFile(cfg.StateDir)
	if err != nil {
		return err
	}
	set := map[string]bool{}
	if flags != nil {
		flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
	}
	given := func(field string) bool {
		f, ok := reflect.TypeFor[Config]().FieldByName(field)
		if !ok {
			panic("agent: no Config field " + field)
		}
		if _, ok := os.LookupEnv(f.Tag.Get("env")); ok {
			return true
		}
		return set[f.Tag.Get("flag")]
	}
	if s.Mode != nil && !given("Mode") {
		cfg.Mode = *s.Mode
	}
	if s.Isolation != nil && !given("Isolation") {
		cfg.Isolation = *s.Isolation
	}
	if s.Interface != nil && !given("Interface") {
		cfg.Interface = *s.Interface
	}
	if s.LinkMTU != nil && !given("LinkMTU") {
		cfg.LinkMTU = *s.LinkMTU
	}
	if s.LogLevel != nil && !given("LogLevel") {
		cfg.LogLevel = *s.LogLevel
	}
	if s.MapPoll != nil && !given("MapPoll") {
		cfg.MapPoll, _ = time.ParseDuration(*s.MapPoll) // checked by ReadNodeFile
	}
	if s.DNS != nil && !given("DNS") {
		cfg.DNS = *s.DNS
	}
	if s.DNSUpstream != nil && !given("DNSUpstream") {
		cfg.DNSUpstream = strings.Join(*s.DNSUpstream, ",")
	}
	if s.EgressAllowed != nil && !given("EgressAllowed") {
		cfg.EgressAllowed = strings.Join(*s.EgressAllowed, ",")
	}
	if s.KillSwitch != nil && !given("KillSwitch") {
		cfg.KillSwitch = *s.KillSwitch
	}
	if s.AllowLAN != nil && !given("AllowLAN") {
		cfg.AllowLAN = *s.AllowLAN
	}
	if s.FailClosedAfterCrash != nil && !given("FailClosedAfterCrash") {
		cfg.FailClosedAfterCrash = *s.FailClosedAfterCrash
	}
	if s.RouteScope != nil && !given("RouteScope") {
		cfg.RouteScope = *s.RouteScope
	}
	applyLinkSettings(cfg, s, given)
	return nil
}

// applyLinkSettings is ApplyNodeFile for the links' settings: the loss
// rule, reality's connect bound and unsent bound.
func applyLinkSettings(cfg *Config, s NodeSettings, given func(field string) bool) {
	if s.RedialOnLoss != nil && !given("RedialOnLoss") {
		cfg.RedialOnLoss = *s.RedialOnLoss
	}
	if s.RedialLossThreshold != nil && !given("RedialLossThreshold") {
		cfg.RedialLossThreshold = *s.RedialLossThreshold
	}
	if s.RedialMinWait != nil && !given("RedialMinWait") {
		cfg.RedialMinWait, _ = time.ParseDuration(*s.RedialMinWait) // checked by ReadNodeFile
	}
	if s.RedialMaxPerHour != nil && !given("RedialMaxPerHour") {
		cfg.RedialMaxPerHour = *s.RedialMaxPerHour
	}
	if s.ConnectTimeout != nil && !given("ConnectTimeout") {
		cfg.ConnectTimeout, _ = time.ParseDuration(*s.ConnectTimeout) // checked by ReadNodeFile
	}
	if s.NotSentLowat != nil && !given("NotSentLowat") {
		cfg.NotSentLowat, _ = notSentLowat(*s.NotSentLowat) // checked by ReadNodeFile
	}
}

// ReadNodeFile reads and checks NodeFile in dir: a regular file (no
// symlink) of the service's user (root), readable by no one else
// (checkOperatorFileOwnerMode); none is no settings. Every error but a state
// directory that can't be opened is a *ConfigError naming the file.
func ReadNodeFile(dir string) (NodeSettings, error) {
	var s NodeSettings
	data, ok, err := readOperatorFile(dir, NodeFile, nodeFileLimit)
	if err != nil || !ok {
		return s, err
	}
	path := filepath.Join(dir, NodeFile)
	if err := decodeSettings(data, &s); err != nil {
		return s, &ConfigError{fmt.Errorf("%s: %w", path, err)}
	}
	if err := s.check(); err != nil {
		return s, &ConfigError{fmt.Errorf("%s: %w", path, err)}
	}
	return s, nil
}

// readOperatorFile reads the operator's file name (NodeFile, ConfigFile)
// in the state directory dir: a regular file (no symlink) of the
// service's user (root), readable by no one else
// (checkOperatorFileOwnerMode); false when there is none. Every error but a
// state directory that can't be opened is a *ConfigError naming the file.
func readOperatorFile(dir, name string, limit int64) ([]byte, bool, error) {
	d, err := openTrustedDir(dir)
	if err != nil {
		return nil, false, fmt.Errorf("state directory: %w", err)
	}
	defer func() { _ = d.Close() }()
	data, fi, err := d.read(name, false, limit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, &ConfigError{err}
	}
	if uid, ok := fileOwner(fi); ok {
		if err := checkOperatorFileOwnerMode(filepath.Join(dir, name), uid, os.Geteuid(), fi.Mode().Perm()); err != nil {
			return nil, false, &ConfigError{err}
		}
	}
	return data, true, nil
}

// checkOperatorFileOwnerMode refuses an operator's file (NodeFile,
// ConfigFile) that isn't the agent's user's (euid: root, as the service
// runs) or that others may read: the operator's settings are root's
// alone, 0600. A non-root agent (a
// test) can't read a root file of 0600, so its own uid stands in for
// root.
func checkOperatorFileOwnerMode(path string, uid, euid int, perm fs.FileMode) error {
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

// check checks each value as Config.Validate would, naming its key.
func (s NodeSettings) check() error {
	var errs []error
	bad := func(key string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("key %q: %w", key, err))
		}
	}
	if s.Mode != nil {
		bad("mode", checkMode(*s.Mode))
	}
	if s.Isolation != nil {
		_, err := supervisor.ParseIsolation(string(*s.Isolation))
		bad("isolation", err)
	}
	if s.Interface != nil {
		bad("interface", checkInterfaceName(*s.Interface))
	}
	if s.RouteScope != nil {
		bad("routes", checkRouteScope(*s.RouteScope))
	}
	if s.LinkMTU != nil {
		bad("link_mtu", checkLinkMTU(*s.LinkMTU))
	}
	if s.LogLevel != nil {
		_, err := ParseLevel(*s.LogLevel)
		bad("log_level", err)
	}
	duration := func(key string, v *string, check func(time.Duration) error) {
		if v == nil {
			return
		}
		d, err := time.ParseDuration(*v)
		if err != nil {
			err = fmt.Errorf("%q: want a duration like 5s", *v)
		} else {
			err = check(d)
		}
		bad(key, err)
	}
	duration("map_poll", s.MapPoll, checkMapPoll)
	duration("redial_min_wait", s.RedialMinWait, checkRedialMinWait)
	duration("connect_timeout", s.ConnectTimeout, checkConnectTimeout)
	if s.RedialLossThreshold != nil {
		bad("redial_loss_threshold", checkRedialLossThreshold(*s.RedialLossThreshold))
	}
	if s.RedialMaxPerHour != nil {
		bad("redial_max_per_hour", checkRedialMaxPerHour(*s.RedialMaxPerHour))
	}
	if s.NotSentLowat != nil {
		_, err := notSentLowat(*s.NotSentLowat)
		bad("notsent_lowat", err)
	}
	if s.DNSUpstream != nil {
		for _, u := range *s.DNSUpstream {
			ups, err := ParseUpstreams(u)
			if err == nil && len(ups) != 1 {
				err = fmt.Errorf("DNS upstream %q: want one IP or IP:port per entry", u)
			}
			bad("dns_upstream", err)
		}
	}
	if s.EgressAllowed != nil {
		for _, p := range *s.EgressAllowed {
			got, err := Config{EgressAllowed: p}.EgressAllowedPrefixes()
			if err == nil && len(got) != 1 {
				err = fmt.Errorf("egress allowed %q: want one prefix per entry", p)
			}
			bad("egress_allowed", err)
		}
	}
	return errors.Join(errs...)
}
