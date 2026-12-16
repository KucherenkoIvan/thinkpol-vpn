package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
)

// testHost is the host's adapters as tests see them: fakes that touch
// nothing on the host, and loud ones where a test should have set its own
// (the TUN, the route table, the OS resolver configuration). No test
// takes the host's agent lock (hostlock_unix_test.go locks files of its
// own).
func testHost() Host {
	return Host{
		WorkerHost: WorkerHost{
			NewConfigurator: func(netcfg.Owner) (netcfg.Configurator, error) {
				return nil, errors.New("no configurator in this test")
			},
			NewTUN: func(string, int) (wgtun.Device, error) {
				return nil, errors.New("no TUN in this test")
			},
			Transports: Transports,
		},
		DeviceHost: DeviceHost{
			NewGuard: func() routetable.Guard { return nil },
			NewRouteTable: func(*slog.Logger, routetable.Guard) (RouteEnforcer, error) {
				return noRouteTable{}, nil
			},
			ClearConfig:     func(netcfg.Owner) error { return nil },
			ClearRouteTable: func(routetable.Guard) error { return nil },
			SetSystemDNS: func(dns.SystemConfig) (dns.System, error) {
				return nil, errors.New("no resolver configuration in this test")
			},
			SystemUpstreams: func([]netip.Addr) ([]netip.Addr, error) {
				return nil, errors.New("no system upstreams in this test")
			},
			NewKillSwitch: (&memKillSwitches{}).new,
		},
	}
}

func testPlatform() Platform {
	return Platform{
		Host:          testHost(),
		LockHost:      func() (func(), error) { return func() {}, nil },
		RestoreDNS:    func() error { return nil },
		ConnectRecord: &memConnectRecord{},
		Inspect: Inspector{
			Interface: func(string) netcfg.InterfaceReport {
				return netcfg.InterfaceReport{Unreadable: "no interfaces in this test"}
			},
			Routes: func() netcfg.Inspection {
				return netcfg.Inspection{RoutesUnreadable: "no routes in this test", RulesUnreadable: "no rules in this test"}
			},
			Guard: func(context.Context) routetable.GuardReport {
				return routetable.GuardReport{Unreadable: "no guard in this test"}
			},
			KillSwitch: func(context.Context) firewall.KillSwitchReport {
				return firewall.KillSwitchReport{Unreadable: "no kill switch in this test"}
			},
			DNS:     func(context.Context) dns.HostReport { return dns.HostReport{Unreadable: "no resolvers in this test"} },
			DropIns: func() DropInReport { return DropInReport{Unreadable: "no service in this test"} },
		},
	}
}

// markAsks records the options of each Transports call, the logger
// apart (unlogged: calls without one).
type markAsks struct {
	mu       sync.Mutex
	asks     []TransportOptions
	unlogged int
}

// transports is a Host's Transports giving reg, recording what it was
// asked for.
func (a *markAsks) transports(reg *transport.Registry) func(TransportOptions) (*transport.Registry, error) {
	return func(o TransportOptions) (*transport.Registry, error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if o.Log == nil {
			a.unlogged++
		}
		o.Log = nil
		a.asks = append(a.asks, o)
		return reg, nil
	}
}

func (a *markAsks) unloggedCalls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.unlogged
}

func (a *markAsks) got() []TransportOptions {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.asks)
}

// A device's sockets and the supervisor's (the root namespace's) are
// marked past the route table; a worker's, in its namespace, are not,
// nor a device's that routes the overlay alone (the OS routes its links).
// Each gets the node's connect timeout, unsent bound, loss threshold and
// transport options, a worker through its config.
func TestTransportsMarkSocketsPerMode(t *testing.T) {
	s := newTestSpace(t)
	_, reg := memoryRegistry(t)
	options := map[string]json.RawMessage{reality.Name: json.RawMessage(`{"coalesce":true}`)}
	for _, tc := range []struct {
		name  string
		keys  NodeKeys
		mode  Mode
		scope routetable.RouteScope
		mark  bool
		lowat NotSentLowat
		want  TransportOptions // the unsent bound's part
	}{
		{"device", s.b, ModeDevice, routetable.RouteScopeAll, true, NotSentLowatAuto, TransportOptions{NotSentAuto: true}},
		{"supervisor", s.a, ModeServer, routetable.RouteScopeAll, true, "65536", TransportOptions{NotSentLowat: 65536}},
		{"device, overlay only", s.b, ModeDevice, routetable.RouteScopeOverlay, false, "0", TransportOptions{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asks markAsks
			plat := testPlatform()
			plat.Transports = asks.transports(reg)
			cfg := testConfig(s.stateDir(t, tc.keys, 1))
			cfg.Mode, cfg.RouteScope, cfg.ConnectTimeout, cfg.NotSentLowat = tc.mode, tc.scope, 3*time.Second, tc.lowat
			cfg.RedialLossThreshold, cfg.TransportOptions = 2.5, options
			n, err := Prepare(cfg, Logs{}, plat)
			if err != nil {
				t.Fatal(err)
			}
			if n.Mode() != tc.mode {
				t.Fatalf("mode %s", n.Mode())
			}
			if _, err := n.Adapters(nil); errors.Is(err, ErrUnsupported) {
				t.Skip(err)
			} else if err != nil {
				t.Fatal(err)
			}
			want := tc.want
			want.MarkSockets, want.ConnectTimeout, want.LossThreshold, want.Options = tc.mark, 3*time.Second, 0.025, options
			if asks.unloggedCalls() != 0 {
				t.Error("transports asked for without the node's logger")
			}
			if got := asks.got(); !reflect.DeepEqual(got, []TransportOptions{want}) {
				t.Errorf("transports asked %+v", got)
			}
		})
	}
	t.Run("worker", func(t *testing.T) {
		w := newRunningNode()
		defer w.stop()
		var asks markAsks
		base := w.dataPlane(reg, NodeKeys{}, nil)
		base.Namespace.Transports = asks.transports(reg)
		sess := newFakeSession(s.id)
		wc, err := WorkerConfig{Keys: s.a, Trust: s.trust(), Map: s.build(t, 1), ConnectTimeout: 3 * time.Second, NotSentAuto: true,
			LossRedial: path.LossRedial{Threshold: 0.025}, TransportOptions: options}.Encode()
		if err != nil {
			t.Fatal(err)
		}
		sess.config <- wc
		done := make(chan error, 1)
		go func() { done <- serveSpace(base.Log, base)(w.ctx, sess.Session) }()
		w.applied(t, 1)
		w.stop()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if asks.unloggedCalls() != 0 {
			t.Error("a worker's transports asked for without its logger")
		}
		if got := asks.got(); !reflect.DeepEqual(got, []TransportOptions{{ConnectTimeout: 3 * time.Second, NotSentAuto: true, LossThreshold: 0.025, Options: options}}) {
			t.Errorf("transports asked %+v", got)
		}
	})
}

// Clearing one owner failing doesn't keep the other's leftovers; an OS
// without an adapter for an owner has nothing to clear.
func TestClearingTheNetworkTriesBothOwners(t *testing.T) {
	var owners []netcfg.Owner
	clearOwner := func(o netcfg.Owner) error {
		owners = append(owners, o)
		if o == netcfg.OwnerRouteTable {
			return errors.New("no routing socket today")
		}
		return nil
	}
	h := DeviceHost{
		NewGuard:        func() routetable.Guard { return nil },
		ClearRouteTable: func(routetable.Guard) error { return clearOwner(netcfg.OwnerRouteTable) },
		ClearConfig:     clearOwner,
	}
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	h.clearNetwork(log)
	if !slices.Equal(owners, []netcfg.Owner{netcfg.OwnerRouteTable, netcfg.OwnerOverlay}) {
		t.Errorf("cleared %v", owners)
	}
	if got := out.String(); strings.Count(got, "removing a previous run's routes failed") != 1 ||
		!strings.Contains(got, "route-table: no routing socket today") {
		t.Errorf("log %q", got)
	}
	out.Reset()
	h.ClearRouteTable = func(routetable.Guard) error { return fmt.Errorf("netcfg: %w", errors.ErrUnsupported) }
	h.ClearConfig = func(netcfg.Owner) error { return fmt.Errorf("netcfg: %w", errors.ErrUnsupported) }
	h.clearNetwork(log)
	if out.Len() != 0 {
		t.Errorf("unsupported: %q", out.String())
	}
}

// noRouteTable is the test platform's route table: it takes every Want
// and changes nothing, so a device's data plane runs in route-table mode,
// as in production, and the host's routing stays as it is.
type noRouteTable struct{}

func (noRouteTable) Enforce(context.Context, routetable.Want) error { return nil }
func (noRouteTable) Status() routetable.Status                      { return routetable.Status{Enforced: true} }
func (noRouteTable) Close() error                                   { return nil }

// memConnectRecord is a ConnectRecord in memory, of one boot.
type memConnectRecord struct {
	mu      sync.Mutex
	connect bool
	ok      bool
}

func (r *memConnectRecord) Load() (bool, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.connect, r.ok, nil
}

func (r *memConnectRecord) Save(connect bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.connect, r.ok = connect, true
	return nil
}

// A device's overlay MTU raise hold is the engine's default unless a
// shorter one is set (the lab's).
func TestDeviceHostMTURaiseHold(t *testing.T) {
	for set, want := range map[time.Duration]time.Duration{
		0:               dataplane.DefaultMTURaiseHold,
		2 * time.Second: 2 * time.Second,
		time.Hour:       dataplane.DefaultMTURaiseHold,
	} {
		if d := (DeviceHost{MTURaiseHold: set}).mtuRaiseHold(); d != want {
			t.Errorf("the hold set to %v: %v, want %v", set, d, want)
		}
	}
}

// The node's unsent bound reaches the reality transport: zero leaves the
// kernel's default, auto each link's own.
func TestTransportsTakeTheUnsentBound(t *testing.T) {
	for _, set := range []TransportOptions{{}, {NotSentLowat: 65536}, {NotSentAuto: true}} {
		reg, err := Transports(set)
		if err != nil {
			t.Fatal(err)
		}
		tr, ok := reg.Get(reality.Name)
		if !ok {
			t.Fatal("no reality transport")
		}
		if n, auto := tr.(*reality.Transport).NotSent(); n != set.NotSentLowat || auto != set.NotSentAuto {
			t.Errorf("unsent bound %+v set: %d, auto %v", set, n, auto)
		}
	}
}

// The node's loss threshold reaches the reality transport, which judges
// its links' loss windows by it.
func TestTransportsTakeTheLossThreshold(t *testing.T) {
	for _, set := range []float64{0, 0.025} {
		reg, err := Transports(TransportOptions{LossThreshold: set})
		if err != nil {
			t.Fatal(err)
		}
		tr, ok := reg.Get(reality.Name)
		if !ok {
			t.Fatal("no reality transport")
		}
		if got := tr.(*reality.Transport).LossThreshold(); got != set {
			t.Errorf("loss threshold %v set: %v", set, got)
		}
	}
}

// The node's connect timeout reaches the reality transport; zero is its
// default.
func TestTransportsTakeTheConnectTimeout(t *testing.T) {
	for set, want := range map[time.Duration]time.Duration{0: reality.DefaultConnectTimeout, 3 * time.Second: 3 * time.Second} {
		reg, err := Transports(TransportOptions{ConnectTimeout: set})
		if err != nil {
			t.Fatal(err)
		}
		tr, ok := reg.Get(reality.Name)
		if !ok {
			t.Fatal("no reality transport")
		}
		if got := tr.(*reality.Transport).ConnectTimeout(); got != want {
			t.Errorf("connect timeout %v set: %v, want %v", set, got, want)
		}
	}
}

// Transports hands reality its own options object: one reality refuses
// is an error, not a node running without it.
func TestTransportsConfiguresReality(t *testing.T) {
	for raw, ok := range map[string]bool{"": true, `{"coalesce":true}`: true, `{"coalesce":1}`: false, `{"coalesced":true}`: false} {
		_, err := Transports(TransportOptions{Options: map[string]json.RawMessage{reality.Name: json.RawMessage(raw)}})
		if (err == nil) != ok {
			t.Errorf("reality's options %q: %v", raw, err)
		}
	}
}
