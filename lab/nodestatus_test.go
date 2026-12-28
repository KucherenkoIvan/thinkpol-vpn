//go:build lab

package lab_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// onSIGHUPOnly has a node read a new map at a SIGHUP alone, not by its
// map poll (startUpEnv).
const onSIGHUPOnly = "THINKPOL_LAB_MAP_POLL=1h"

// upCommand is the command line of `thinkpol up` with args on node n, after
// env (NAME=value) if any: the node's settings are its config.json's
// (configure), and it checks its map file every second, not every five.
// Every lab test starts its nodes' `thinkpol up` through here, so a change
// to how a node starts is made once.
func upCommand(env []string, args ...string) []string {
	return slices.Concat([]string{"env", "THINKPOL_LAB_MAP_POLL=1s"}, env, []string{"thinkpol", "up"}, args)
}

// startUp starts `thinkpol up` with args on node n (upCommand), stopped when
// the test ends.
func startUp(t *testing.T, n *lab.Node, args ...string) *lab.Process {
	t.Helper()
	return n.Start(t, upCommand(nil, args...)...)
}

// startUpEnv is startUp with env (NAME=value) over the lab's own.
func startUpEnv(t *testing.T, n *lab.Node, env string, args ...string) *lab.Process {
	t.Helper()
	return n.Start(t, upCommand([]string{env}, args...)...)
}

// configure writes node n's config.json: the lab's default for a node of
// its name, with each of over, a JSON object of what the test sets
// otherwise, merged into it in turn (objects key by key, anything else
// replaced). A server-* runs closed off, a namespace per worker, and allows
// ingress, relay and egress; any other node starts in mode tunnel. Both have
// every transport. Only config.json has a node run closed off, never its map
// (TP-111).
func configure(t *testing.T, n *lab.Node, over ...string) {
	t.Helper()
	base := `{"mode": "tunnel", "transports": {"reality": {}, "udp": {}, "p2p": {}}}`
	if strings.HasPrefix(n.Name, "server-") {
		base = `{"isolation": "supervisor", "ingress": {}, "relay": {}, "egress": {}, "transports": {"reality": {}, "udp": {}, "p2p": {}}}`
	}
	var config map[string]any
	for _, s := range append([]string{base}, over...) {
		var o map[string]any
		if err := json.Unmarshal([]byte(s), &o); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		config = merge(config, o)
	}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writePrivate(t, n, configPath, data)
}

func merge(into, over map[string]any) map[string]any {
	if into == nil {
		return over
	}
	for k, v := range over {
		a, aok := into[k].(map[string]any)
		b, bok := v.(map[string]any)
		if aok && bok {
			v = merge(a, b)
		}
		into[k] = v
	}
	return into
}

// containerIsolation is for a node whose container closes it off (configure).
const containerIsolation = `{"isolation": "container"}`

// egressTo is a server whose egress and dials may reach prefixes
// (configure): the lab's networks are private, which both refuse.
func egressTo(prefixes ...netip.Prefix) string {
	b, _ := json.Marshal(prefixes)
	return `{"egress": {"private_prefixes": ` + string(b) + `}}`
}

// maxSendMTU is udp's options object capping its links' network MTU.
func maxSendMTU(mtu int) string { return fmt.Sprintf(`{"max_send_mtu": %d}`, mtu) }

// nodeStatus is the part of `thinkpol status -json` the lab reads
// (the localapi package doc, "JSON"; the Status message in
// proto/thinkpol/localapi/v1/localapi.proto). 64-bit integers are strings.
type nodeStatus struct {
	Isolation  string `json:"isolation"`
	SpaceID    string `json:"space_id"`
	MapVersion string `json:"map_version"`
	Removed    bool   `json:"removed"`
	Connection string `json:"connection"`
	Retrying   bool   `json:"retrying"`
	Health     struct {
		Level    string   `json:"level"`
		Problems []string `json:"problems"`
		// Rejected is what config.json doesn't let the node take of its map.
		Rejected []struct {
			Item   string `json:"item"`
			Reason string `json:"reason"`
		} `json:"rejected"`
		// PluginsDown are the transports whose program doesn't run.
		PluginsDown []struct {
			Item   string `json:"item"`
			Reason string `json:"reason"`
		} `json:"plugins_down"`
	} `json:"health"`
	Reach *struct {
		EntryNodesUp int    `json:"entry_nodes_up"`
		EntryNodes   int    `json:"entry_nodes"`
		Via          string `json:"via"`
	} `json:"reach"`
	DataPlane *struct {
		MTU     int    `json:"mtu"`
		IPv6    bool   `json:"ipv6"`
		IPv6Off string `json:"ipv6_off"`
		Peers   []struct {
			LastHandshake *time.Time `json:"last_handshake"`
		} `json:"peers"`
		LastApplyError string            `json:"last_apply_error"`
		Neighbors      []neighborStatus  `json:"neighbors"`
		Counters       map[string]string `json:"counters"`
		Interface      string            `json:"interface"`
	} `json:"data_plane"`
	Workers []struct {
		SpaceID string `json:"space_id"`
		Ready   bool   `json:"ready"`
	} `json:"workers"`
	SplitTunnel            string `json:"split_tunnel"`
	SplitTunnelUnavailable bool   `json:"split_tunnel_unavailable"`
	AgentVersion           string `json:"agent_version"`
	PublicListeners        []struct {
		Transport string `json:"transport"`
		Routed    string `json:"routed"`
	} `json:"public_listeners"`
	Mode           string `json:"mode"`
	LastRunCrashed bool   `json:"last_run_crashed"`
	RulesEnforced  bool   `json:"rules_enforced"`
	Uplink         *struct {
		Interface string `json:"interface"`
		IPv4      bool   `json:"ipv4"`
		IPv6      bool   `json:"ipv6"`
		Error     string `json:"error"`
	} `json:"uplink"`
	KillSwitch struct {
		LANSubnets []netip.Prefix `json:"local_network_subnets"`
	} `json:"kill_switch"`
	Exits []struct {
		Name string `json:"name"`
	} `json:"exits"`
	Exit       string `json:"exit"`
	EntryNodes []struct {
		NodeID string `json:"node_id"`
		Name   string `json:"name"`
	} `json:"entry_nodes"`
	SchemaVersion int `json:"schema_version"`

	raw string
}

type neighborStatus struct {
	NodeID    string `json:"node_id"`
	Up        bool   `json:"up"`
	Suspended bool   `json:"suspended"`
	// UpSince is zero while down (`null`).
	UpSince time.Time `json:"up_since"`
	// Redials of a degraded link (a uint64, which protojson writes as a string).
	Redials string       `json:"redials"`
	Links   []linkStatus `json:"links"`
}

type linkStatus struct {
	Transport string `json:"transport"`
	Dialed    bool   `json:"dialed"`
	Endpoint  int    `json:"endpoint"`
	Active    bool   `json:"active"`
	Up        bool   `json:"up"`
	// Health is its transport's verdict as last pulled ("unspecified" on
	// a link never asked), HealthReason why it isn't healthy.
	Health       string `json:"health"`
	HealthReason string `json:"health_reason"`
	// RTT and MinRTT are durations as protojson writes them, "0.0276s".
	RTT        string `json:"rtt"`
	MinRTT     string `json:"min_rtt"`
	PacketsOut string `json:"packets_out"`
	BytesOut   string `json:"bytes_out"`
	// Diag is its transport's diagnostics: reality's resent_share (once a
	// window was judged), unsent_bound and records_out, and with
	// coalescing on records_at_cap.
	Diag map[string]string `json:"diag"`
}

// resentShare is the outer connection's resent share over its latest
// judged window; false before one.
func (l linkStatus) resentShare() (float64, bool) {
	v, ok := l.Diag["resent_share"]
	if !ok {
		return 0, false
	}
	share, err := strconv.ParseFloat(v, 64)
	return share, err == nil
}

// unsentBound is the outer connection's TCP_NOTSENT_LOWAT as its
// transport set it; false where it shows none.
func (l linkStatus) unsentBound() (int, bool) {
	n, err := strconv.Atoi(l.Diag["unsent_bound"])
	return n, err == nil
}

// errSchemaVersion: the status is of a schema the lab doesn't read; no
// retry changes that.
var errSchemaVersion = errors.New("schema version")

// parseStatus reads `thinkpol status -json`'s output.
func parseStatus(out string) (nodeStatus, error) {
	var st nodeStatus
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		return nodeStatus{}, fmt.Errorf("status -json: %w\n%s", err, out)
	}
	if st.SchemaVersion != localapi.SchemaVersion {
		return nodeStatus{}, fmt.Errorf("status -json: %w %d, the lab reads %d", errSchemaVersion, st.SchemaVersion, localapi.SchemaVersion)
	}
	st.raw = out
	return st, nil
}

// readStatus is node n's `thinkpol status -json`, with extra flags (such as
// -socket) if any.
func readStatus(n *lab.Node, timeout time.Duration, flags ...string) (nodeStatus, error) {
	out, err := execRead(n, timeout, append([]string{"thinkpol", "status", "-json"}, flags...)...)
	if err != nil {
		return nodeStatus{}, err
	}
	return parseStatus(out)
}

// checkStatus fails the test unless node n's status passes every check now.
func checkStatus(t *testing.T, n *lab.Node, checks ...statusCheck) nodeStatus {
	t.Helper()
	st, err := readStatus(n, execTimeout)
	if err == nil {
		err = st.check(checks...)
	}
	if err != nil {
		t.Fatalf("%s: %v", n.Name, err)
	}
	return st
}

// statusCheck is a fact a status shows: nil when it does, else what it
// shows instead.
type statusCheck func(nodeStatus) error

// waitStatus waits up to a minute for node n's status to pass every check,
// and returns that status.
func waitStatus(t *testing.T, n *lab.Node, checks ...statusCheck) nodeStatus {
	t.Helper()
	return waitStatusFor(t, n, 60*time.Second, nil, checks...)
}

// waitStatusFor waits up to timeout for node n's status, read with flags,
// to pass every check, and returns that status.
func waitStatusFor(t *testing.T, n *lab.Node, timeout time.Duration, flags []string, checks ...statusCheck) nodeStatus {
	t.Helper()
	st, err := statusWithin(n, timeout, flags, checks...)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// statusWithin waits up to timeout for node n's status, read with flags, to
// pass every check: for callers that return the failure rather than fail
// the test.
func statusWithin(n *lab.Node, timeout time.Duration, flags []string, checks ...statusCheck) (nodeStatus, error) {
	deadline := time.Now().Add(timeout)
	var last nodeStatus // the last status read, kept through later read errors
	for {
		st, err := readStatus(n, pollTimeout, flags...)
		switch {
		case errors.Is(err, errSchemaVersion):
			return nodeStatus{}, fmt.Errorf("%s: %w", n.Name, err)
		case err == nil:
			last = st
			if err = st.check(checks...); err == nil {
				return st, nil
			}
		}
		if time.Now().After(deadline) {
			if last.raw != "" && st.raw == "" {
				return last, fmt.Errorf("%s: not within %s: %w; the last status read:\n%s", n.Name, timeout, err, last.raw)
			}
			return last, fmt.Errorf("%s: not within %s: %w", n.Name, timeout, err)
		}
		time.Sleep(200 * time.Millisecond) //nolint:forbidigo // as lab.Eventually, which would fail the test
	}
}

// check is nil when st passes every check, else the first failure with the
// status it read.
func (st nodeStatus) check(checks ...statusCheck) error {
	for _, c := range checks {
		if err := c(st); err != nil {
			return fmt.Errorf("%w; status:\n%s", err, st.raw)
		}
	}
	return nil
}

func (st nodeStatus) hasProblem(code string) bool { return slices.Contains(st.Health.Problems, code) }

// counter is a data-plane counter by name, and whether the status has it.
func (st nodeStatus) counter(name string) (uint64, bool) {
	if st.DataPlane == nil {
		return 0, false
	}
	s, ok := st.DataPlane.Counters[name]
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	return v, err == nil
}

// closedOff: whether the node runs closed off, and otherwise in a mode.
func closedOff(want bool) statusCheck {
	return func(st nodeStatus) error {
		if got := st.Isolation != ""; got != want || got == (st.Mode == "tunnel" || st.Mode == "lan") {
			return fmt.Errorf("isolation %q, mode %q, want closed off %t", st.Isolation, st.Mode, want)
		}
		return nil
	}
}

// What the node's own side does; no other test spells these out.
var (
	tunnelStopped = tunnel("stopped")
	tunnelRunning = tunnel("running")
	tunnelServing = tunnel("serving")
)

func tunnel(want string) statusCheck {
	return func(st nodeStatus) error {
		if st.Connection != want {
			return fmt.Errorf("tunnel %q, want %q", st.Connection, want)
		}
		return nil
	}
}

// reach: up of a node's entry nodes answer, of all it has.
func reach(up, all int) statusCheck {
	return func(st nodeStatus) error {
		if st.Reach == nil || st.Reach.EntryNodesUp != up || st.Reach.EntryNodes != all {
			return fmt.Errorf("reach %+v, want %d of %d entry nodes", st.Reach, up, all)
		}
		return nil
	}
}

// mapApplied: the node runs map version, applied: one that runs closed off serves it,
// any other's data plane is up on it, and nothing is being retried. A
// server's version shows once its serve of that map has ended; serving
// and nothing retried mean every listener of it serves. It passes only
// with at least one worker, each ready: sandboxed, and routed to by the
// listeners, which serve a new listener only once its workers are (or
// after StopTimeout, a worker not ready then failing this check). The
// workers apply the map after; their log says when.
func mapApplied(version string) statusCheck {
	return func(st nodeStatus) error {
		switch {
		case st.MapVersion != version:
			return fmt.Errorf("map version %s, want %s", st.MapVersion, version)
		case st.Retrying:
			return fmt.Errorf("retrying map version %s", version)
		case st.Removed:
			return fmt.Errorf("removed from its space in map version %s", version)
		case st.Isolation != "":
			if len(st.Workers) == 0 {
				return fmt.Errorf("map version %s, no workers yet", version)
			}
			for _, w := range st.Workers {
				if !w.Ready {
					return fmt.Errorf("map version %s, worker of space %s not ready", version, w.SpaceID)
				}
			}
			return tunnelServing(st)
		case st.DataPlane == nil:
			return fmt.Errorf("map version %s, no data plane", version)
		case st.DataPlane.LastApplyError != "":
			return fmt.Errorf("map version %s: applying it failed at %q", version, st.DataPlane.LastApplyError)
		}
		return tunnelRunning(st)
	}
}

// health: the node's health level is level, with each of problems among
// its problems.
func health(level string, problems ...string) statusCheck {
	return func(st nodeStatus) error {
		if st.Health.Level != level {
			return fmt.Errorf("health %s %v, want %s", st.Health.Level, st.Health.Problems, level)
		}
		for _, p := range problems {
			if !st.hasProblem(p) {
				return fmt.Errorf("health %s %v, want %s among them", st.Health.Level, st.Health.Problems, p)
			}
		}
		return nil
	}
}

// problem: code is among the node's health problems.
func problem(code string) statusCheck {
	return func(st nodeStatus) error {
		if !st.hasProblem(code) {
			return fmt.Errorf("no %s among the problems %v", code, st.Health.Problems)
		}
		return nil
	}
}

// noProblem: code is not among the node's health problems.
func noProblem(code string) statusCheck {
	return func(st nodeStatus) error {
		if st.hasProblem(code) {
			return fmt.Errorf("%s among the problems %v", code, st.Health.Problems)
		}
		return nil
	}
}

// uplink: a server's uplink is iface, carrying IPv4 and IPv6 as v4 and v6
// say.
func uplink(iface string, v4, v6 bool) statusCheck {
	return func(st nodeStatus) error {
		if u := st.Uplink; u == nil || u.Interface != iface || u.IPv4 != v4 || u.IPv6 != v6 {
			return fmt.Errorf("uplink %+v, want %s with ipv4 %v, ipv6 %v", u, iface, v4, v6)
		}
		return nil
	}
}

// routeTableEnforced: a device's route table enforces its rules. Its
// counters are in the status when it enforces them and also when it
// failed (route_table_not_enforced), so both are read.
func routeTableEnforced(st nodeStatus) error {
	if _, ok := st.counter("route_table.routes"); !ok {
		return fmt.Errorf("the route table enforces nothing")
	}
	return noProblem("route_table_not_enforced")(st)
}

// dataPlaneUp: a device's data plane is up.
func dataPlaneUp(st nodeStatus) error {
	if st.DataPlane == nil {
		return fmt.Errorf("no data plane")
	}
	return nil
}

// linkUp: a device has a neighbor whose link is up.
func linkUp(st nodeStatus) error {
	if st.DataPlane != nil && slices.ContainsFunc(st.DataPlane.Neighbors, func(n neighborStatus) bool { return n.Up }) {
		return nil
	}
	return fmt.Errorf("no neighbor up")
}

// ipv6Off: a device's overlay carries no IPv6.
func ipv6Off(st nodeStatus) error {
	if st.DataPlane == nil || st.DataPlane.IPv6 || st.DataPlane.IPv6Off == "" {
		return fmt.Errorf("the overlay's IPv6 is not off")
	}
	return nil
}
