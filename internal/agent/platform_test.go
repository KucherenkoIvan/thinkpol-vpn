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
	"testing/synctest"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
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
			Subnets:       func() []netip.Prefix { return nil },
			NewKillSwitch: (&memKillSwitches{}).new,
			PassUsers:     func([]uint32) error { return nil },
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
			Service: func() []string { return nil },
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
// Each gets config.json's transport options, a worker through its config.
func TestTransportsMarkSocketsPerMode(t *testing.T) {
	s := newTestSpace(t)
	_, reg := memoryRegistry(t)
	for _, tc := range []struct {
		name  string
		keys  NodeKeys
		mode  Mode
		scope routetable.RouteScope
		mark  bool
	}{
		{"device", s.b, ModeDevice, routetable.RouteScopeAll, true},
		{"supervisor", s.a, ModeServer, routetable.RouteScopeAll, true},
		{"device, overlay only", s.b, ModeDevice, routetable.RouteScopeOverlay, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asks markAsks
			plat := testPlatform()
			plat.Transports = asks.transports(reg)
			cfg := testConfig(s.nodeDir(t, tc.keys, 1))
			cfg.Mode, cfg.Defaults.RouteScope = tc.mode, tc.scope
			cfg.TransportOptions = map[string]json.RawMessage{"udp": json.RawMessage(`{"max_send_mtu":1400}`)}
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
			want := TransportOptions{Options: cfg.TransportOptions}
			if asks.unloggedCalls() != 0 {
				t.Error("transports asked for without the node's logger")
			}
			got := asks.got()
			for i := range got {
				if got[i].MarkSockets() != tc.mark {
					t.Errorf("sockets marked: %v, want %v", !tc.mark, tc.mark)
				}
				if got[i].Direct.Listen == nil || got[i].Direct.Control == nil {
					t.Error("no direct ways, or not kept on the physical network")
				}
				got[i].MarkSockets, got[i].Direct = nil, direct.Options{}
			}
			if !reflect.DeepEqual(got, []TransportOptions{want}) {
				t.Errorf("transports asked %+v", got)
			}
		})
	}
	t.Run("worker", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			_, reg := memoryRegistry(t)
			w := newRunningNode()
			defer w.stop()
			var asks markAsks
			base := w.dataPlane(reg, NodeKeys{}, nil)
			base.Namespace.Transports = asks.transports(reg)
			sess := newFakeSession(s.id)
			wc, err := WorkerConfig{Keys: s.a, Trust: s.trust(), Map: s.build(t, 1),
				TransportOptions: map[string]json.RawMessage{"reality": json.RawMessage(`{"coalesce":false}`)}}.Encode()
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
			got := asks.got()
			for i := range got {
				if got[i].Direct.Listen == nil || got[i].Direct.Control != nil {
					t.Error("a worker without direct ways, or with a device's")
				}
				got[i].Direct = direct.Options{}
			}
			if !reflect.DeepEqual(got, []TransportOptions{{
				Options: map[string]json.RawMessage{"reality": json.RawMessage(`{"coalesce":false}`)}}}) {
				t.Errorf("transports asked %+v", got)
			}
		})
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
func (noRouteTable) Changed() <-chan struct{}                       { return nil }
func (noRouteTable) Close() error                                   { return nil }

// memConnectRecord is a ConnectRecord in memory, of one boot.
type memConnectRecord struct {
	mu      sync.Mutex
	connect bool
	ok      bool
	saved   func() // if set, called by Save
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
	if r.saved != nil {
		r.saved()
	}
	return nil
}

// reality's options are the node's where config.json sets them, else the
// product's defaults: its connect timeout and an unsent bound of each
// link's own (auto).
func TestRealitysOptionsDefaultToTheProducts(t *testing.T) {
	for options, want := range map[string]struct {
		connect time.Duration
		notSent int
		auto    bool
	}{
		"":   {reality.DefaultConnectTimeout, 0, true},
		"{}": {reality.DefaultConnectTimeout, 0, true},
		`{"connect_timeout": "3s", "unsent_limit_bytes": 65536}`: {3 * time.Second, 65536, false},
		`{"unsent_limit_bytes": 0}`:                              {reality.DefaultConnectTimeout, 0, false},
	} {
		var o TransportOptions
		if options != "" {
			o.Options = map[string]json.RawMessage{reality.Name: json.RawMessage(options)}
		}
		reg, err := Transports(o)
		if err != nil {
			t.Fatal(err)
		}
		tr, _ := reg.Get(reality.Name)
		r := tr.(*reality.Transport)
		if n, auto := r.NotSent(); r.ConnectTimeout() != want.connect || n != want.notSent || auto != want.auto {
			t.Errorf("options %q: connect timeout %v, unsent bound %d, auto %v, want %+v", options, r.ConnectTimeout(), n, auto, want)
		}
	}
}
