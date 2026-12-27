package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// deviceNode is device b of the test space as `thinkpol up` runs it, on
// virtual TUNs.
type deviceNode struct {
	*runningNode
	node *Node
	// failTUN makes the next TUN fail to come up.
	failTUN chan struct{}
	// events are the node's.
	events *heardEvents
}

// deviceOpt adjusts device b: prepare sets its config and platform
// (every host fake) before it is prepared, node sees the prepared node
// before it runs, and tuning its data plane's tuning (fast paths and
// retries already). It runs with a route table, as a device does: the
// test platform's does nothing unless prepare gives it another.
type deviceOpt struct {
	prepare func(*Config, *Platform)
	node    func(*Node)
	tuning  func(*tuning)
}

// startDevice starts device b with opts.
func startDevice(t *testing.T, s *testSpace, reg *transport.Registry, connect bool, opts ...deviceOpt) *deviceNode {
	t.Helper()
	cfg := testConfig(s.nodeDir(t, s.b, 1))
	cfg.Connect = connect
	rn := newRunningNode()
	failTUN := make(chan struct{}, 1)
	logs, err := NewLogs("debug", rn.log)
	if err != nil {
		t.Fatal(err)
	}
	plat := testPlatform()
	plat.NewConfigurator = func(netcfg.Owner) (netcfg.Configurator, error) { return rn.ifc, nil }
	plat.NewTUN = rn.virtualTUN(failTUN)
	for _, o := range opts {
		if o.prepare != nil {
			o.prepare(&cfg, &plat)
		}
	}
	n, err := Prepare(cfg, logs, plat)
	if err != nil {
		t.Fatal(err)
	}
	n.restore() // as Adapters does, under the host lock
	n.openMaps(nil)
	rn.status = n.Status
	d := &deviceNode{runningNode: rn, node: n, failTUN: failTUN, events: newHeardEvents(t)}
	n.Subscribe(d.events.add)
	for _, o := range opts {
		if o.node != nil {
			o.node(n)
		}
	}
	n.tuning = tuning{path: fastPaths, retryAfter: testRetry}
	for _, o := range opts {
		if o.tuning != nil {
			o.tuning(&n.tuning)
		}
	}
	go func() { rn.done <- n.run(rn.ctx, reg, rn.maps) }()
	t.Cleanup(func() {
		rn.stop()
		select {
		case <-rn.done:
			if n.Conn.Refused() != 0 {
				t.Errorf("the connection refused %d moves", n.Conn.Refused())
			}
		case <-time.After(10 * time.Second):
			t.Error("the node didn't stop")
		}
		if t.Failed() {
			t.Logf("log:\n%s", rn.log)
		}
	})
	return d
}

func (d *deviceNode) tunnel(t *testing.T, want ConnectionState) Status {
	t.Helper()
	var st Status
	soon(t, func() bool { st = d.node.Status(); return st.Connection == want })
	return st
}

// linked is the tunnel running with its first hop up: what WireGuard sends
// before that isn't answered, nor held against the exit.
func (d *deviceNode) linked(t *testing.T) {
	t.Helper()
	d.tunnel(t, ConnectionRunning)
	soon(t, func() bool {
		return slices.ContainsFunc(neighborsOf(d.node.Status()), func(n path.NeighborStatus) bool { return n.Up })
	})
}

func TestADeviceConnectsAndDisconnects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, false)
		a4, a6 := overlay(1)
		b4, b6 := overlay(2)
		ctx := context.Background()

		// Started disconnected: nothing runs, the maps are followed.
		st := b.tunnel(t, ConnectionStopped)
		if st.DataPlane != nil || st.ClosedOff() || st.Space != s.id || st.MapVersion != 1 {
			t.Fatalf("status %+v", st)
		}
		if h := st.Health(); h.Level != HealthDown || !slices.Equal(h.Problems, []Problem{ProblemStopped}) {
			t.Fatalf("health %+v", h)
		}
		b.maps <- s.build(t, 2)
		soon(t, func() bool { return b.node.Status().MapVersion == 2 })
		if b.tuns.Load() != 0 {
			t.Fatal("a TUN while disconnected")
		}

		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		st = b.tunnel(t, ConnectionRunning)
		if st.DataPlane == nil || !st.DataPlane.IPv6 || len(st.DataPlane.Peers) != 1 || st.DataPlane.Peers[0].ID != s.a.ID {
			t.Fatalf("data plane %+v", st.DataPlane)
		}
		b.ping(t, b4, a4)
		b.ping(t, b6, a6)
		soon(t, func() bool { return b.node.Status().Health().Level == HealthOK })
		if err := b.node.Connect(ctx); err != nil || b.tuns.Load() != 1 {
			t.Fatalf("connecting again: %v, %d TUNs", err, b.tuns.Load())
		}

		if err := b.node.Disconnect(ctx); err != nil {
			t.Fatal(err)
		}
		if st := b.node.Status(); st.Connection != ConnectionStopped || st.DataPlane != nil {
			t.Fatalf("after Disconnect: %+v", st)
		}
		if b.answered(b4, a4, 500*time.Millisecond) {
			t.Fatal("answered while disconnected")
		}

		// A start that fails is Connect's error, and the device stays down.
		b.failTUN <- struct{}{}
		var se *StartError
		if err := b.node.Connect(ctx); !errors.As(err, &se) || se.Step != StepTUN {
			t.Fatalf("got %v, want a StartError at %s", err, StepTUN)
		}
		b.tunnel(t, ConnectionStopped)

		// Back up on the latest map.
		b.maps <- s.build(t, 3)
		soon(t, func() bool { return b.node.Status().MapVersion == 3 })
		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		b.ping(t, b4, a4)
		b.applied(t, 3)

		// Removed while connected: it waits, and is back with the next map
		// that has it.
		b.maps <- s.buildWithout(t, 4, s.b)
		soon(t, func() bool { st = b.node.Status(); return st.MapVersion == 4 && st.Connection == ConnectionRemoved })
		if !st.Removed || st.DataPlane != nil || !slices.Contains(st.Health().Problems, ProblemRemoved) {
			t.Fatalf("removed: %+v", st)
		}
		b.maps <- s.build(t, 5)
		b.tunnel(t, ConnectionRunning)
		b.ping(t, b4, a4)
		// Up each time it came up, on the map it came up on; nothing for the
		// start that failed.
		b.events.are(t, Event{EventConnected, 2}, Event{EventConnected, 3},
			Event{EventRemovedFromSpace, 4}, Event{EventBackInSpace, 5}, Event{EventConnected, 5})

		// Stopped, it says so.
		b.stop()
		if err := <-b.done; err != nil {
			t.Fatal(err)
		}
		if st := b.node.Status(); st.Connection != ConnectionStopped || st.DataPlane != nil {
			t.Fatalf("stopped: %+v", st)
		}
		b.done <- nil // for the cleanup
		if err := b.node.Disconnect(ctx); !errors.Is(err, ports.ErrNotRunning) {
			t.Fatalf("got %v, want ErrNotRunning", err)
		}
	})
}

// A status read while the data plane stops (removed from the space, then
// stopped) shows the state before or the state after, never a mix such as
// "removed, old version".
func TestStatusIsWholeWhileTheDataPlaneStops(t *testing.T) {
	s := newTestSpace(t)
	_, reg := memoryRegistry(t)
	startNode(t, reg, s.a, s.verified(t, 1))
	b := startDevice(t, s, reg, true)

	type view struct {
		version   uint64
		tunnel    ConnectionState
		removed   bool
		dataPlane bool
		retrying  bool
	}
	seen := map[view]int{}
	// Reading all along is the test: no fake clock, which would stand still.
	readUntil := func(want view) {
		t.Helper()
		for start := time.Now(); ; {
			st := b.node.Status()
			v := view{st.MapVersion, st.Connection, st.Removed, st.DataPlane != nil, st.Retrying}
			seen[v]++
			if v == want {
				return
			}
			if time.Since(start) > 10*time.Second {
				t.Fatalf("still %+v, want %+v", v, want)
			}
		}
	}
	running, removed := view{1, ConnectionRunning, false, true, false}, view{2, ConnectionRemoved, true, false, false}
	back, stopped := view{3, ConnectionRunning, false, true, false}, view{3, ConnectionStopped, false, false, false}
	readUntil(running)
	clear(seen) // the start's
	b.maps <- s.buildWithout(t, 2, s.b)
	readUntil(removed)
	b.maps <- s.build(t, 3)
	readUntil(back)
	disconnected := make(chan error, 1)
	go func() { disconnected <- b.node.Disconnect(context.Background()) }()
	readUntil(stopped)
	if err := <-disconnected; err != nil {
		t.Fatal(err)
	}

	whole := []view{running, removed, back, stopped}
	for v, n := range seen {
		if !slices.Contains(whole, v) {
			t.Errorf("read %d times: version %d, %s, removed %v, data plane %v, retrying %v",
				n, v.version, v.tunnel, v.removed, v.dataPlane, v.retrying)
		}
	}
}

// A device removed while it was down keeps a Connect for when it is back.
func TestARemovedDeviceConnectsOnceBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, false, deviceOpt{prepare: func(c *Config, _ *Platform) {
			writeFile(t, c.MapPath(), s.buildWithout(t, 1, s.b), 0o600)
		}})
		ctx := context.Background()
		if st := b.node.Status(); !st.Removed || st.ClosedOff() {
			t.Fatalf("status %+v", st)
		}
		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		if st := b.node.Status(); st.Connection != ConnectionRemoved {
			t.Fatalf("status %+v", st)
		}
		b.maps <- s.build(t, 1) // not newer
		b.maps <- s.build(t, 2)
		st := b.tunnel(t, ConnectionRunning)
		if st.ClosedOff() || st.Removed || st.MapVersion != 2 {
			t.Fatalf("status %+v", st)
		}
		b4, _ := overlay(2)
		a4, _ := overlay(1)
		b.ping(t, b4, a4)
		if got := b.log.String(); strings.Count(got, "back in space") != 1 {
			t.Errorf("log %q", got)
		}
		b.events.are(t, Event{EventRemovedFromSpace, 1}, Event{EventBackInSpace, 2}, Event{EventConnected, 2})
	})
}

// A map whose rules the OS routing table can't take is an event, told
// once while it fails; the Apply is retried.
func TestARouteTableNotEnforcedIsAnEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		table := &wantsTable{}
		b := startDevice(t, s, reg, true, deviceOpt{
			prepare: func(_ *Config, p *Platform) {
				p.NewRouteTable = func(*slog.Logger, routetable.Guard) (RouteEnforcer, error) { return table, nil }
			},
		})
		b.tunnel(t, ConnectionRunning)
		table.mu.Lock()
		table.failing = 2
		table.mu.Unlock()
		b.maps <- s.build(t, 2)
		b.events.are(t, Event{EventConnected, 1}, Event{EventRouteTableNotEnforced, 2})
		b.applied(t, 2)
	})
}

// The route table failing on its own is told as the status says so; once
// it recovered on its own, failing again is told again.
func TestARouteTableNotEnforcedIsToldAgainAfterItRecovered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		table := &wantsTable{}
		b := startDevice(t, s, reg, true, deviceOpt{
			prepare: func(_ *Config, p *Platform) {
				p.NewRouteTable = func(*slog.Logger, routetable.Guard) (RouteEnforcer, error) { return table, nil }
			},
		})
		b.tunnel(t, ConnectionRunning)
		// Each flip lands as the map's Apply enforces, before the publish
		// after it; the runner takes the maps in order.
		table.breakAtNextEnforce(true)
		b.maps <- s.build(t, 2)
		b.events.are(t, Event{EventConnected, 1}, Event{EventRouteTableNotEnforced, 2})
		table.breakAtNextEnforce(false)
		b.maps <- s.build(t, 3)
		soon(t, func() bool { st := b.node.Status(); return st.MapVersion == 3 && st.DataPlane.RouteTable.Error == "" })
		table.breakAtNextEnforce(true)
		b.maps <- s.build(t, 4)
		b.events.are(t, Event{EventConnected, 1}, Event{EventRouteTableNotEnforced, 2}, Event{EventRouteTableNotEnforced, 4})
	})
}

// A node that returns reads disconnected: its first start failed, or it
// stopped while it waited out of its space.
func TestAStoppedNodeReadsDisconnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))

		failed := startDevice(t, s, reg, true, deviceOpt{prepare: func(_ *Config, p *Platform) {
			p.NewTUN = func(string, int) (wgtun.Device, error) { return nil, errors.New("no TUN today") }
		}})
		if err := <-failed.done; err == nil {
			t.Fatal("the first start didn't fail")
		}
		failed.done <- nil // for the cleanup
		if st := failed.node.Status(); st.Connection != ConnectionStopped {
			t.Errorf("after a failed first start: %+v", st)
		}

		removed := startDevice(t, s, reg, true, deviceOpt{prepare: func(c *Config, _ *Platform) {
			writeFile(t, c.MapPath(), s.buildWithout(t, 1, s.b), 0o600)
		}})
		removed.tunnel(t, ConnectionRemoved)
		removed.stop()
		if err := <-removed.done; err != nil {
			t.Fatal(err)
		}
		removed.done <- nil
		if st := removed.node.Status(); st.Connection != ConnectionStopped || !st.Removed {
			t.Errorf("stopped while removed: %+v", st)
		}
		removed.events.are(t, Event{EventRemovedFromSpace, 1})
	})
}

// A subscriber that reads the status as it hears an event sees what the
// event says.
func TestTheStatusShowsWhatAnEventSays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		sys := &fakeSystem{failSets: 1}
		type seen struct {
			ev Event
			st Status
		}
		var mu sync.Mutex
		var heard []seen
		b := startDevice(t, s, reg, true, deviceOpt{
			prepare: func(c *Config, p *Platform) {
				c.DNS = true
				p.SetSystemDNS = sys.Set
				p.SystemUpstreams = func([]netip.Addr) ([]netip.Addr, error) { return nil, nil }
			},
			node: func(n *Node) {
				n.Subscribe(func(ev Event) {
					st := n.Status()
					mu.Lock()
					defer mu.Unlock()
					heard = append(heard, seen{ev, st})
				})
			},
			tuning: func(t *tuning) { t.dnsPort = 5353 },
		})
		b.events.are(t, Event{EventConnected, 1}, Event{EventDNSUnprotected, 1})
		b.maps <- s.buildWithout(t, 2, s.b)
		b.events.are(t, Event{EventConnected, 1}, Event{EventDNSUnprotected, 1}, Event{EventRemovedFromSpace, 2})
		b.maps <- s.build(t, 3)
		b.events.are(t, Event{EventConnected, 1}, Event{EventDNSUnprotected, 1}, Event{EventRemovedFromSpace, 2},
			Event{EventBackInSpace, 3}, Event{EventConnected, 3})
		soon(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(heard) == 5 })

		mu.Lock()
		defer mu.Unlock()
		for _, h := range heard {
			st := h.st
			var shows bool
			switch h.ev.Kind {
			case EventConnected:
				shows = st.Connection == ConnectionRunning && st.DataPlane != nil
			case EventDNSUnprotected:
				shows = st.Connection == ConnectionRunning && st.DNSUnprotected
			case EventRemovedFromSpace:
				shows = st.Removed && st.Connection == ConnectionRemoved && st.DataPlane == nil
			case EventBackInSpace:
				shows = !st.Removed
			}
			if !shows || st.MapVersion != h.ev.MapVersion {
				t.Errorf("%s at version %d, status %+v", h.ev.Kind, h.ev.MapVersion, st)
			}
		}
	})
}

// A subscriber's panic is logged; the node goes on, and so do the other
// subscribers.
func TestAPanickingSubscriberDoesNotStopTheNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		after := newHeardEvents(t)
		b := startDevice(t, s, reg, true, deviceOpt{node: func(n *Node) {
			n.Subscribe(func(Event) { panic("a subscriber's bug") })
			n.Subscribe(after.add)
		}})
		b.events.are(t, Event{EventConnected, 1})
		// Told in order: the subscriber after the panicking one hears the
		// event once the panic was logged.
		after.are(t, Event{EventConnected, 1})
		if !logMatches(b.log.String(), `level=ERROR msg="an event subscriber panicked"`) {
			t.Error("the subscriber's panic isn't logged")
		}
		b4, _ := overlay(2)
		a4, _ := overlay(1)
		b.ping(t, b4, a4)
	})
}

func TestAServerRefusesConnect(t *testing.T) {
	s := newTestSpace(t)
	n, err := Prepare(serverConfig(s.nodeDir(t, s.a, 1)), Logs{}, testPlatform())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []func(context.Context) error{n.Connect, n.Disconnect} {
		if err := f(context.Background()); !errors.Is(err, domain.ErrClosedOff) {
			t.Fatalf("got %v, want ErrClosedOff", err)
		}
	}
	// Until its server runs it reads like a device not running.
	n.restore()
	if st := n.Status(); st.Connection != ConnectionStopped || !st.ClosedOff() {
		t.Fatalf("connection %v, closed off %v; want %v, closed off", st.Connection, st.ClosedOff(), ConnectionStopped)
	}
}

type stubWorkerReporter struct {
	workers []supervisor.WorkerInfo
	reports map[netmap.SpaceID][]byte
}

func (s stubWorkerReporter) Workers() []supervisor.WorkerInfo   { return s.workers }
func (stubWorkerReporter) Listeners() []supervisor.ListenerInfo { return nil }
func (stubWorkerReporter) Egress() supervisor.EgressInfo        { return supervisor.EgressInfo{} }

// The status carries why a worker's process ended as its code, not the
// error's text.
func TestWorkerLastExitInStatus(t *testing.T) {
	space := netmap.SpaceID{0x01}
	st := (&report{
		isolation: supervisor.IsolationContainer,
		workers: stubWorkerReporter{workers: []supervisor.WorkerInfo{{Space: space, Ready: false, Starts: 1,
			LastExit: "start: no such file", LastExitReason: supervisor.ExitSpawnFailed}}},
	}).status()
	if len(st.Workers) != 1 || st.Workers[0].LastExit != supervisor.ExitSpawnFailed {
		t.Fatalf("workers %+v", st.Workers)
	}
}

func (s stubWorkerReporter) Report(space netmap.SpaceID) ([]byte, error) {
	if b, ok := s.reports[space]; ok {
		return b, nil
	}
	return nil, supervisor.ErrNoReport
}

// A server shows its own space's worker's report, and says so when a ready
// worker gives none that can be read.
func TestAServersDataPlaneIsItsWorkersReport(t *testing.T) {
	own, other := netmap.SpaceID{1}, netmap.SpaceID{2}
	good := []byte(`{"MTU":1300,"Neighbors":[{"Up":true}]}`)
	for name, tc := range map[string]struct {
		space  netmap.SpaceID
		ready  bool
		report []byte
		mtu    int // 0: no data plane
		err    DataPlaneError
	}{
		"a report":              {own, true, good, 1300, ""},
		"data plane down":       {own, true, []byte("null"), 0, ""},
		"no answer":             {own, true, nil, 0, DataPlaneNoAnswer},
		"not JSON":              {own, true, []byte("too large"), 0, DataPlaneBadReport},
		"other types":           {own, true, []byte(`{"MTU":"wide"}`), 0, DataPlaneBadReport},
		"not ready":             {own, false, good, 0, ""},
		"another space's alone": {other, true, good, 0, ""},
	} {
		sup := stubWorkerReporter{workers: []supervisor.WorkerInfo{{Space: tc.space, Ready: tc.ready}}}
		if tc.report != nil {
			sup.reports = map[netmap.SpaceID][]byte{tc.space: tc.report}
		}
		st := (&report{isolation: supervisor.IsolationContainer, space: own, workers: sup}).status()
		mtu := 0
		if st.DataPlane != nil {
			mtu = st.DataPlane.MTU
		}
		if mtu != tc.mtu || st.DataPlaneError != tc.err {
			t.Errorf("%s: mtu %d, error %q; want %d, %q", name, mtu, st.DataPlaneError, tc.mtu, tc.err)
		}
	}
}

func TestAWorkersReportKeepsEverythingItSays(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 123, time.UTC)
	want := dataplane.Status{ReadAt: now, MTU: 1300, IPv6: true, LastApplyError: dataplane.StepRouter, Exit: true, NamesUnanswered: true,
		Peers: []dataplane.PeerStatus{{ID: netmap.NodeID{1}, Device: "overlay", FirstHop: netmap.NodeID{2},
			Addresses: []netip.Addr{netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("fd00::1")}, LastHandshake: now, RxBytes: 7}},
		Neighbors: []path.NeighborStatus{{Node: path.NodeID{2}, Up: true, UpFor: time.Second, UpSince: now,
			Links: []path.LinkStatus{{Transport: "reality", Active: true, Up: true, QueueFull: 3, WGControlQueueFull: 5, QueueExpired: 7,
				Diag: map[string]string{"unsent_bound": "312500"}}}}},
		Egresses: []router.EgressStatus{{Name: "overlay", QueueFull: 4}},
		Skipped:  []dataplane.Skip{{Node: netmap.NodeID{3}}},
		Router:   router.Counters{NoRoute: 2}, Path: path.Counters{UnsentBoundRefused: 9},
	}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	space := netmap.SpaceID{1}
	sup := stubWorkerReporter{workers: []supervisor.WorkerInfo{{Space: space, Ready: true}}, reports: map[netmap.SpaceID][]byte{space: b}}
	if got := (&report{isolation: supervisor.IsolationContainer, space: space, workers: sup}).status().DataPlane; !reflect.DeepEqual(got, &want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestReachCountsTheRelaysThatAnswer(t *testing.T) {
	relay1, relay2, exit := netmap.NodeID{1}, netmap.NodeID{2}, netmap.NodeID{3}
	device := func(up1, up2 bool, hop netmap.NodeID) Status {
		dp := &dataplane.Status{
			Neighbors: []path.NeighborStatus{{Node: path.NodeID(relay1), Up: up1}, {Node: path.NodeID(relay2), Up: up2}},
			Peers: []dataplane.PeerStatus{{ID: relay1, Name: "relay-1", FirstHop: relay2}, {ID: relay2},
				{ID: exit, Name: "exit", Exit: true, FirstHop: hop}},
		}
		dp.Rules.DefaultExitNodes[0] = exit
		return Status{Connection: ConnectionRunning, DataPlane: dp}
	}
	for name, tc := range map[string]struct {
		st   Status
		want *Reach
	}{
		"all answer":               {device(true, true, relay1), &Reach{2, 2, "relay-1"}},
		"no packet yet":            {device(true, true, netmap.NodeID{}), &Reach{2, 2, ""}},
		"one answers":              {device(true, false, relay1), &Reach{1, 2, "relay-1"}},
		"through one without name": {device(true, true, relay2), &Reach{2, 2, relay2.String()}},
		"none answers":             {device(false, false, netmap.NodeID{}), &Reach{0, 2, ""}},
		"none dialed out yet":      {Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{}}, &Reach{}},
		"only the overlay routed":  {Status{Connection: ConnectionRunning, Mode: routetable.ModeLAN, DataPlane: device(true, true, relay1).DataPlane}, &Reach{2, 2, ""}},
		"another device in reach": {func() Status {
			st := device(false, true, relay2)
			st.DataPlane.Neighbors = append(st.DataPlane.Neighbors, path.NeighborStatus{Node: path.NodeID{9}, Up: true})
			st.sleepers = []path.NodeID{{9}}
			return st
		}(), &Reach{1, 2, relay2.String()}},
		"stopped":                {Status{Connection: ConnectionStopped}, nil},
		"a server's come and go": {Status{Isolation: supervisor.IsolationContainer, DataPlane: device(true, true, relay1).DataPlane}, nil},
	} {
		if got := tc.st.Reach(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestWhatSleepsIsNoRelayNorDown(t *testing.T) {
	relay, phone := netmap.NodeID{1}, netmap.NodeID{2}
	s := netmap.Section{Peers: []netmap.Peer{{ID: relay}, {ID: phone, Sleeps: true}}, Links: []netmap.Link{{Peer: phone}, {Peer: relay}}}
	if got := entryNodes(s, nil); len(got) != 1 || got[0].ID != relay {
		t.Errorf("relays %+v", got)
	}
	down := []path.NeighborStatus{{Node: path.NodeID(phone)}, {Node: path.NodeID(relay)}}
	if got := withoutAsleep(down, sleepers(s)); !reflect.DeepEqual(got, down[1:]) {
		t.Errorf("neighbors %+v", got)
	}
	up := []path.NeighborStatus{{Node: path.NodeID(phone), Up: true}}
	if got := withoutAsleep(up, sleepers(s)); !reflect.DeepEqual(got, up) {
		t.Errorf("neighbors %+v with the link up", got)
	}
}

func TestHealth(t *testing.T) {
	up := path.NeighborStatus{Up: true}
	down := path.NeighborStatus{}
	for _, tc := range []struct {
		name string
		st   Status
		want Health
	}{
		{"running", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{Neighbors: []path.NeighborStatus{up}}}, Health{}},
		{"no neighbors yet", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{}}, Health{}},
		{"no neighbors yet, an endpoint rejected", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{}, Rejected: []Rejected{{What: "link to a over udp", Why: domain.TransportNotAllowed}}},
			Health{HealthDegraded, []Problem{ProblemTransportNotAllowed}}},
		{"stopped", Status{Connection: ConnectionStopped}, Health{HealthDown, []Problem{ProblemStopped}}},
		{"starting", Status{Connection: ConnectionStarting}, Health{HealthDown, []Problem{ProblemStarting}}},
		{"retrying", Status{Connection: ConnectionRetrying, Retrying: true}, Health{HealthDown, []Problem{ProblemRetrying}}},
		{"removed", Status{Connection: ConnectionRemoved, Removed: true}, Health{HealthDown, []Problem{ProblemRemoved}}},
		{"no link up", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{Neighbors: []path.NeighborStatus{down, down}}},
			Health{HealthDown, []Problem{ProblemNoLinkUp}}},
		{"one down", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{Neighbors: []path.NeighborStatus{up, down},
			LastApplyError: dataplane.StepRouter, Skipped: []dataplane.Skip{{}}}},
			Health{HealthDegraded, []Problem{ProblemApplyFailed, ProblemNeighborDown, ProblemSkipped}}},
		{"a p2p link not open", Status{Connection: ConnectionRunning, onlyP2P: []path.NodeID{{7}}, DataPlane: &dataplane.Status{
			Neighbors: []path.NeighborStatus{up, {Node: path.NodeID{7}}}}}, Health{}},
		{"a p2p link alone open", Status{Connection: ConnectionRunning, onlyP2P: []path.NodeID{{7}}, DataPlane: &dataplane.Status{
			Neighbors: []path.NeighborStatus{down, {Node: path.NodeID{7}, Up: true}}}}, Health{HealthDegraded, []Problem{ProblemNeighborDown}}},
		{"route table not enforced", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{
			RouteTable: dataplane.RouteTableStatus{Error: dataplane.RouteTableReapplyFailed, Routes: 9}}},
			Health{HealthDown, []Problem{ProblemRouteTable}}},
		{"rules ahead of the route table", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{
			RouteTable: dataplane.RouteTableStatus{Enforced: true, Routes: 9, RulesAhead: 2}}},
			Health{HealthDegraded, []Problem{ProblemRulesAhead}}},
		{"overlay addresses taken around the route table", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{
			RouteTable: dataplane.RouteTableStatus{Enforced: true, Routes: 9, OverlayAhead: 1}}},
			Health{HealthDown, []Problem{ProblemOverlayRoutesAhead}}},
		{"a corrupt route record, its routes left", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{
			RouteTable: dataplane.RouteTableStatus{Enforced: true, Routes: 9, CorruptRecords: 1, UnownedRoutes: 3}}},
			Health{HealthDegraded, []Problem{ProblemRouteRecordsCorrupt}}},
		{"a corrupt route record, no routes left", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{
			RouteTable: dataplane.RouteTableStatus{Enforced: true, Routes: 9, CorruptRecords: 1}}},
			Health{HealthOK, nil}},
		{"unowned routes without a corrupt record (another program's)", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{
			RouteTable: dataplane.RouteTableStatus{Enforced: true, Routes: 9, UnownedRoutes: 3}}},
			Health{HealthOK, nil}},
		{"leak guard failing, routes in place", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{
			RouteTable: dataplane.RouteTableStatus{Enforced: true, Routes: 9, GuardError: dataplane.RouteTableGuardFailed}}},
			Health{HealthDegraded, []Problem{ProblemGuard}}},
		{"no nf_tables: connected, a loud warning", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{
			RouteTable: dataplane.RouteTableStatus{Enforced: true, Routes: 9, GuardError: dataplane.RouteTableGuardUnsupported}}},
			Health{HealthDegraded, []Problem{ProblemGuardUnsupported}}},
		{"the default rule's exit unanswered", Status{Connection: ConnectionRunning, ExitNodesUnanswered: 1, DefaultExitNodeUnanswered: true, DataPlane: &dataplane.Status{
			Neighbors: []path.NeighborStatus{up}}},
			Health{HealthDown, []Problem{ProblemExitNodeNoHandshake}}},
		{"another exit unanswered", Status{Connection: ConnectionRunning, ExitNodesUnanswered: 1, DataPlane: &dataplane.Status{
			Neighbors: []path.NeighborStatus{up}}},
			Health{HealthDegraded, []Problem{ProblemExitNodeNoHandshake}}},
		{"a rule naming a chain the device doesn't have", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{
			Rules: dataplane.RuleStatus{Skipped: []rules.Skip{{Origin: rules.OriginLocal, Reason: rules.ReasonNoChain}}}}},
			Health{HealthDegraded, []Problem{ProblemRuleChain}}},
		{"the same with only the overlay routed", Status{Connection: ConnectionRunning, Mode: routetable.ModeLAN, DataPlane: &dataplane.Status{
			Rules: dataplane.RuleStatus{Skipped: []rules.Skip{{Origin: rules.OriginLocal, Reason: rules.ReasonNoChain}}}}}, Health{}},
		{"server", Status{Connection: ConnectionServing, Workers: []WorkerStatus{{Ready: true, Starts: 1}}}, Health{}},
		{"server worker down", Status{Connection: ConnectionServing, Workers: []WorkerStatus{{Ready: true, Starts: 3}, {}},
			PublicListeners: []PublicListenerStatus{{Refused: 1}}},
			Health{HealthDown, []Problem{ProblemWorkerDown, ProblemWorkerRestarts, ProblemLinksRefused}}},
		{"server with a device off", Status{Isolation: supervisor.IsolationContainer, Connection: ConnectionServing, DataPlane: &dataplane.Status{Neighbors: []path.NeighborStatus{up, down}}}, Health{}},
		{"server whose worker can't apply the map", Status{Isolation: supervisor.IsolationContainer, Connection: ConnectionServing, DataPlane: &dataplane.Status{LastApplyError: dataplane.StepRouter}},
			Health{HealthDegraded, []Problem{ProblemApplyFailed}}},
		{"most names unanswered", Status{Connection: ConnectionRunning, DataPlane: &dataplane.Status{NamesUnanswered: true}},
			Health{HealthDegraded, []Problem{ProblemDNSNoAnswer}}},
		{"server whose worker's names are mostly unanswered", Status{Isolation: supervisor.IsolationContainer, Connection: ConnectionServing, DataPlane: &dataplane.Status{NamesUnanswered: true}},
			Health{HealthDegraded, []Problem{ProblemDNSNoAnswer}}},
		{"server whose egress interface is down", Status{Connection: ConnectionServing, Egress: &supervisor.EgressInfo{Interface: "exit0", Err: supervisor.EgressInterfaceDown}},
			Health{HealthDegraded, []Problem{ProblemEgressInterface}}},
		{"server whose egress interface is up", Status{Connection: ConnectionServing, Egress: &supervisor.EgressInfo{Interface: "exit0", Uplink: "exit0", IPv4: true}}, Health{}},
		{"server retrying", Status{Connection: ConnectionServing, Retrying: true}, Health{HealthDegraded, []Problem{ProblemRetrying}}},
	} {
		if got := tc.st.Health(); got.Level != tc.want.Level || !slices.Equal(got.Problems, tc.want.Problems) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestSplitTunnelIsStoredByTheService(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true)
		ctx := context.Background()
		file := filepath.Join(b.node.cfg.DataDir, folder.PreferencesFile)
		st := b.tunnel(t, ConnectionRunning)
		if st.SplitTunnel != "space" || !st.RulesEnforced || st.SplitTunnelUnavailable {
			t.Fatalf("status %+v", st)
		}
		if err := b.node.SetSplitTunnel(ctx, "nope"); !errors.Is(err, domain.ErrUnknownSplitTunnel) {
			t.Fatalf("got %v", err)
		}
		if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a refused choice wrote the file: %v", err)
		}
		// The test space has no chain to build "off" from: the choice
		// is kept and enforced failing closed, and said so.
		if err := b.node.SetSplitTunnel(ctx, "off"); !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
			t.Fatalf("got %v, want ErrSplitTunnelUnavailable", err)
		}
		st = b.node.Status()
		if st.SplitTunnel != "off" || !st.SplitTunnelUnavailable || !slices.Contains(st.Health().Problems, ProblemSplitTunnelUnavailable) {
			t.Fatalf("status %+v", st)
		}
		wantSplitTunnel(t, b.node, "off")
		// Read back at the next start.
		n, err := Prepare(b.node.cfg, Logs{}, testPlatform())
		if err != nil || n.Status().SplitTunnel != "off" {
			t.Fatalf("restart: %v", err)
		}
		if err := b.node.SetSplitTunnel(ctx, "space"); err != nil {
			t.Fatal(err)
		}
		if st := b.node.Status(); st.SplitTunnel != "space" || st.SplitTunnelUnavailable {
			t.Fatalf("status %+v", st)
		}
		wantSplitTunnel(t, b.node, "space")
		// A server has no rules of its own.
		if a, err := Prepare(serverConfig(s.nodeDir(t, s.a, 1)), Logs{}, testPlatform()); err != nil || !errors.Is(a.SetSplitTunnel(ctx, "off"), domain.ErrClosedOff) {
			t.Fatalf("server: %v", err)
		}
	})
}

// A preset set before the node's data plane runs is taken once it does:
// the request never holds up the run that would take it, and nothing
// shows it before the data plane follows it.
func TestASplitTunnelSetBeforeTheNodeRunsIsTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		set := make(chan error, 1)
		b := startDevice(t, s, reg, true, deviceOpt{node: func(n *Node) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			go func() {
				defer cancel()
				set <- n.SetSplitTunnel(ctx, "domestic-direct")
			}()
			// While SetSplitTunnel waits for the data plane, nothing is
			// stored or shown.
			bubble.Pass(time.Second)
			select {
			case err := <-set:
				t.Fatalf("SetSplitTunnel returned %v before the data plane ran", err)
			default:
			}
			wantSplitTunnel(t, n, "space")
		}})
		select {
		case err := <-set:
			if err != nil && !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
				t.Fatalf("SetSplitTunnel: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("SetSplitTunnel never returned")
		}
		b.tunnel(t, ConnectionRunning)
		wantSplitTunnel(t, b.node, "domestic-direct")
	})
}

// A preset request whose caller gives up before the data plane takes it
// changes nothing: Status, preferences.pb and the next start all keep
// the preset the data plane enforces.
func TestASplitTunnelRequestTheNodeNeverTookChangesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true, deviceOpt{node: func(n *Node) {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			if err := n.SetSplitTunnel(ctx, "domestic-direct"); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("got %v, want the context's error", err)
			}
			wantSplitTunnel(t, n, "space")
		}})
		b.tunnel(t, ConnectionRunning)
		wantSplitTunnel(t, b.node, "space")
		if n, err := Prepare(b.node.cfg, Logs{}, testPlatform()); err != nil || n.Status().SplitTunnel != "space" {
			t.Fatalf("restart: %v", err)
		}
	})
}

// A preset set while the device is disconnected is the one its next
// Connect enforces.
func TestASplitTunnelSetWhileDisconnectedIsTakenByTheConnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, false)
		ctx := context.Background()
		b.tunnel(t, ConnectionStopped)
		if err := b.node.SetSplitTunnel(ctx, "domestic-direct"); err != nil {
			t.Fatal(err)
		}
		wantSplitTunnel(t, b.node, "domestic-direct")
		if err := b.node.Connect(ctx); err != nil && !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
			t.Fatal(err)
		}
		if st := b.tunnel(t, ConnectionRunning); st.DataPlane == nil {
			t.Fatalf("status %+v", st)
		}
		wantSplitTunnel(t, b.node, "domestic-direct")
	})
}

// errLayout is a layout that fails (tuning.tableFault, the route
// table's).
var errLayout = errors.New("laying out failed")

// A preset whose layout fails before the router takes it is stored and
// shown as not enforced while the router keeps the previous one; the
// caller hears it, the retry's Apply keeps failing while the router does,
// and once it can the Apply lays out the rules the engine kept.
func TestASplitTunnelWhoseLayoutFailsIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		var failing atomic.Bool
		var tries atomic.Int32
		b := startDevice(t, s, reg, true, deviceOpt{tuning: func(tu *tuning) {
			tu.tableFault = func() error {
				if failing.Load() {
					tries.Add(1)
					return errLayout
				}
				return nil
			}
		}})
		b.tunnel(t, ConnectionRunning)
		failing.Store(true)
		if err := b.node.SetSplitTunnel(context.Background(), "domestic-direct"); !errors.Is(err, ErrSplitTunnelNotEnforced) || !errors.Is(err, errLayout) {
			t.Fatalf("got %v, want ErrSplitTunnelNotEnforced wrapping the layout's error", err)
		}
		notEnforced := func() {
			t.Helper()
			st := b.node.Status()
			if st.SplitTunnel != "domestic-direct" || st.RulesEnforced || st.SplitTunnelUnavailable || st.RulesIncomplete || !st.Retrying ||
				!slices.Contains(st.Health().Problems, ProblemSplitTunnelNotEnforced) || slices.Contains(st.Health().Problems, ProblemSplitTunnelIncomplete) {
				t.Fatalf("status %+v, health %+v", st, st.Health())
			}
			if p := st.DataPlane.Rules.SplitTunnel.String(); p != "space" {
				t.Fatalf("the data plane enforces %q", p)
			}
		}
		notEnforced()
		soon(t, func() bool { return tries.Load() >= 3 }) // retried
		notEnforced()
		// The same failure is warned of once, then logged at debug.
		if log := b.log.String(); strings.Count(log, `level=WARN msg="applying the map failed`) != 1 ||
			!strings.Contains(log, `level=DEBUG msg="applying the map failed`) {
			t.Fatalf("the failing retries' log:\n%s", log)
		}
		failing.Store(false)
		soon(t, func() bool { st := b.node.Status(); return st.RulesEnforced && !st.Retrying })
		wantSplitTunnel(t, b.node, "domestic-direct")
		if st := b.node.Status(); st.RulesIncomplete || slices.Contains(st.Health().Problems, ProblemSplitTunnelNotEnforced) ||
			slices.Contains(st.Health().Problems, ProblemSplitTunnelIncomplete) {
			t.Fatalf("status %+v, health %+v", st, st.Health())
		}
	})
}

// heldRouteTable is a device's route table whose Enforce can be held
// (each tells entered what Status shows then, and waits for release) or
// made to fail.
type heldRouteTable struct {
	node       *Node
	hold, fail atomic.Bool
	enforces   atomic.Int32
	entered    chan Status
	release    chan struct{}
}

func newHeldRouteTable() *heldRouteTable {
	return &heldRouteTable{entered: make(chan Status), release: make(chan struct{})}
}

func (h *heldRouteTable) opt() deviceOpt {
	return deviceOpt{
		prepare: func(_ *Config, p *Platform) {
			p.NewRouteTable = func(*slog.Logger, routetable.Guard) (RouteEnforcer, error) { return h, nil }
		},
		node: func(n *Node) { h.node = n },
	}
}

func (h *heldRouteTable) Enforce(context.Context, routetable.Want) error {
	if h.hold.Load() {
		h.entered <- h.node.Status()
		<-h.release
	}
	if h.fail.Load() {
		h.enforces.Add(1)
		return errLayout
	}
	return nil
}

func (h *heldRouteTable) Status() routetable.Status {
	if h.fail.Load() {
		return routetable.Status{Error: routetable.ErrorApply}
	}
	return routetable.Status{Enforced: true}
}

func (h *heldRouteTable) Changed() <-chan struct{} { return nil }

func (h *heldRouteTable) Close() error { return nil }

// A preset the router took, whose OS routing table then fails, is in
// place: the caller hears that the rest of its layout failed, not that
// the previous preset stays, and Status shows the preset enforced with
// what is missing, until the retry's Apply lays it out.
func TestASplitTunnelWhoseRouteTableFailsIsInPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		h := newHeldRouteTable()
		b := startDevice(t, s, reg, true, h.opt())
		b.tunnel(t, ConnectionRunning)
		h.fail.Store(true)
		err := b.node.SetSplitTunnel(context.Background(), "domestic-direct")
		if !errors.Is(err, ErrSplitTunnelIncomplete) || !errors.Is(err, errLayout) || errors.Is(err, ErrSplitTunnelNotEnforced) {
			t.Fatalf("got %v, want ErrSplitTunnelIncomplete wrapping the route table's error", err)
		}
		inPlace := func() {
			t.Helper()
			st := b.node.Status()
			h := st.Health()
			if st.SplitTunnel != "domestic-direct" || !st.RulesEnforced || !st.RulesIncomplete || !st.Retrying ||
				!slices.Contains(h.Problems, ProblemSplitTunnelIncomplete) || !slices.Contains(h.Problems, ProblemRouteTable) ||
				slices.Contains(h.Problems, ProblemSplitTunnelNotEnforced) {
				t.Fatalf("status %+v, health %+v", st, h)
			}
			if p := st.DataPlane.Rules.SplitTunnel.String(); p != "domestic-direct" {
				t.Fatalf("the data plane enforces %q", p)
			}
		}
		inPlace()
		n := h.enforces.Load()
		soon(t, func() bool { return h.enforces.Load() >= n+2 }) // retried
		inPlace()
		h.fail.Store(false)
		soon(t, func() bool { st := b.node.Status(); return !st.RulesIncomplete && !st.Retrying })
		wantSplitTunnel(t, b.node, "domestic-direct")
		if st := b.node.Status(); !st.RulesEnforced || slices.Contains(st.Health().Problems, ProblemSplitTunnelIncomplete) {
			t.Fatalf("status %+v, health %+v", st, st.Health())
		}
	})
}

// A later preset laid out in full ends the retry a failed layout left:
// Status isn't retrying meanwhile.
func TestALaterSplitTunnelEndsTheFailedLayoutsRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		var failing atomic.Bool
		b := startDevice(t, s, reg, true, deviceOpt{tuning: func(tu *tuning) {
			tu.retryAfter = time.Hour // the retry never comes in this test
			tu.tableFault = func() error {
				if failing.Load() {
					return errLayout
				}
				return nil
			}
		}})
		b.tunnel(t, ConnectionRunning)
		ctx := context.Background()
		failing.Store(true)
		if err := b.node.SetSplitTunnel(ctx, "domestic-direct"); !errors.Is(err, ErrSplitTunnelNotEnforced) {
			t.Fatalf("got %v, want ErrSplitTunnelNotEnforced", err)
		}
		if st := b.node.Status(); !st.Retrying {
			t.Fatalf("status %+v", st)
		}
		failing.Store(false)
		if err := b.node.SetSplitTunnel(ctx, "off"); err != nil && !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
			t.Fatal(err)
		}
		st := b.node.Status()
		if st.Retrying || !st.RulesEnforced || st.RulesIncomplete || st.Health().Level != HealthOK && slices.Contains(st.Health().Problems, ProblemRetrying) {
			t.Fatalf("status %+v, health %+v", st, st.Health())
		}
		wantSplitTunnel(t, b.node, "off")
	})
}

// A map whose Apply fails while a failed layout waits for its retry is
// still retried once a later preset is laid out in full (SetRules runs
// none of the Apply's steps), and at once: the switch brings the retry
// forward, so apply_failed ends as soon as the Apply can run.
func TestAFailedMapApplyIsRetriedAfterAPresetSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		var failing atomic.Bool
		b := startDevice(t, s, reg, true, deviceOpt{tuning: func(tu *tuning) {
			tu.retryAfter = time.Hour // only the switch brings the retry
			tu.tableFault = func() error {
				if failing.Load() {
					return errLayout
				}
				return nil
			}
		}})
		b.tunnel(t, ConnectionRunning)
		ctx := context.Background()
		failing.Store(true)
		if err := b.node.SetSplitTunnel(ctx, "domestic-direct"); !errors.Is(err, ErrSplitTunnelNotEnforced) {
			t.Fatalf("got %v, want ErrSplitTunnelNotEnforced", err)
		}
		b.maps <- s.build(t, 2)
		soon(t, func() bool {
			st := b.node.Status()
			return st.MapVersion == 2 && st.DataPlane.LastApplyError != "" && slices.Contains(st.Health().Problems, ProblemApplyFailed)
		})
		failing.Store(false)
		if err := b.node.SetSplitTunnel(ctx, "off"); err != nil && !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
			t.Fatal(err)
		}
		soon(t, func() bool { st := b.node.Status(); return st.DataPlane.LastApplyError == "" && !st.Retrying })
		if st := b.node.Status(); !st.RulesEnforced || st.RulesIncomplete || slices.Contains(st.Health().Problems, ProblemApplyFailed) {
			t.Fatalf("status %+v, health %+v", st, st.Health())
		}
		wantSplitTunnel(t, b.node, "off")
	})
}

// Choosing again the preset whose layout is incomplete is no switch:
// while it is laid out again, Status still shows it incomplete.
func TestASplitTunnelChosenAgainStaysIncompleteWhileLaidOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		h := newHeldRouteTable()
		b := startDevice(t, s, reg, true, h.opt())
		b.tunnel(t, ConnectionRunning)
		h.fail.Store(true)
		if err := b.node.SetSplitTunnel(context.Background(), "domestic-direct"); !errors.Is(err, ErrSplitTunnelIncomplete) {
			t.Fatalf("got %v, want ErrSplitTunnelIncomplete", err)
		}
		shown, err := switchHeld(t, b, h, "domestic-direct")
		if !errors.Is(err, ErrSplitTunnelIncomplete) {
			t.Fatalf("again: got %v, want ErrSplitTunnelIncomplete", err)
		}
		for _, st := range shown {
			if st.SplitTunnel != "domestic-direct" || !st.RulesEnforced || !st.RulesIncomplete {
				t.Fatalf("while laid out again: status %+v", st)
			}
		}
	})
}

// A preset set on a node that stopped is stored and shown for its next
// start, and the caller hears that the node isn't running.
func TestASplitTunnelSetOnAStoppedNodeIsStoredForItsNextStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true)
		b.tunnel(t, ConnectionRunning)
		b.stop()
		select {
		case <-b.done:
		case <-time.After(10 * time.Second):
			t.Fatal("the node didn't stop")
		}
		b.done <- nil // for the cleanup
		if err := b.node.SetSplitTunnel(context.Background(), "domestic-direct"); !errors.Is(err, ports.ErrNotRunning) {
			t.Fatalf("got %v, want ErrNotRunning", err)
		}
		wantSplitTunnel(t, b.node, "domestic-direct")
		if n, err := Prepare(b.node.cfg, Logs{}, testPlatform()); err != nil || n.Status().SplitTunnel != "domestic-direct" {
			t.Fatalf("restart: %v", err)
		}
	})
}

// blockPreferences makes storing a preference fail until the returned
// func is called: its temporary file's name is taken by a directory.
func blockPreferences(t *testing.T, c Config) func() {
	t.Helper()
	tmp := filepath.Join(c.DataDir, "."+folder.PreferencesFile+".new")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(tmp); err != nil {
			t.Fatal(err)
		}
	}
}

// A store that fails while the data plane runs changes nothing: the
// caller hears it, and Status, preferences.pb and the data plane keep
// the split tunnel they had.
func TestASplitTunnelStoreThatFailsChangesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true)
		b.tunnel(t, ConnectionRunning)
		ctx := context.Background()
		if err := b.node.SetSplitTunnel(ctx, "domestic-direct"); err != nil && !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
			t.Fatal(err)
		}
		unblock := blockPreferences(t, b.node.cfg)
		err := b.node.SetSplitTunnel(ctx, "off")
		unblock()
		if err == nil || errors.Is(err, ErrSplitTunnelNotEnforced) || errors.Is(err, rules.ErrSplitTunnelUnavailable) {
			t.Fatalf("got %v, want the store's error", err)
		}
		wantSplitTunnel(t, b.node, "domestic-direct")
		if st := b.node.Status(); !st.RulesEnforced {
			t.Fatalf("status %+v", st)
		}
	})
}

// A store that fails with no data plane running changes nothing either.
func TestASplitTunnelStoreThatFailsWhileStoppedChangesNothing(t *testing.T) {
	s := newTestSpace(t)
	dir := s.nodeDir(t, s.b, 1)
	n, err := Prepare(testConfig(dir), Logs{}, testPlatform())
	if err != nil {
		t.Fatal(err)
	}
	close(n.turns.stopped)
	ctx := context.Background()
	if err := n.SetSplitTunnel(ctx, "off"); !errors.Is(err, ports.ErrNotRunning) {
		t.Fatalf("got %v, want ErrNotRunning", err)
	}
	unblock := blockPreferences(t, n.cfg)
	err = n.SetSplitTunnel(ctx, "domestic-direct")
	unblock()
	if err == nil || errors.Is(err, ports.ErrNotRunning) {
		t.Fatalf("got %v, want the store's error", err)
	}
	wantSplitTunnel(t, n, "off")
}

// switchHeld has b switch to preset with every route table Enforce held,
// and returns what Status showed at each and what SetSplitTunnel said.
// SetSplitTunnel returning while one is held fails t.
func switchHeld(t *testing.T, b *deviceNode, h *heldRouteTable, preset string) ([]Status, error) {
	t.Helper()
	h.hold.Store(true)
	defer h.hold.Store(false)
	set := make(chan error, 1)
	go func() { set <- b.node.SetSplitTunnel(context.Background(), preset) }()
	var shown []Status
	for {
		select {
		case st := <-h.entered:
			shown = append(shown, st)
			select {
			case err := <-set:
				t.Errorf("SetSplitTunnel returned %v before the route table took it", err)
				h.release <- struct{}{}
				return shown, err
			default:
			}
			h.release <- struct{}{}
		case err := <-set:
			if len(shown) == 0 {
				t.Fatal("the switch never changed the route table")
			}
			return shown, err
		}
	}
}

// While the data plane switches presets, Status shows what the router
// enforces, enforced, at every step of the OS routing table's change
// (the engine unlocked): never the previous preset as not enforced once
// the router took the new one. SetSplitTunnel returns only once it is
// all laid out.
func TestASplitTunnelIsShownOnceTheRouterHasIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		h := newHeldRouteTable()
		b := startDevice(t, s, reg, true, h.opt())
		b.tunnel(t, ConnectionRunning)
		shown, err := switchHeld(t, b, h, "domestic-direct")
		for i, st := range shown {
			if p := st.DataPlane.Rules.SplitTunnel.String(); st.SplitTunnel != p || !st.RulesEnforced ||
				slices.Contains(st.Health().Problems, ProblemSplitTunnelNotEnforced) {
				t.Errorf("enforce %d: status shows %q (enforced %v, health %+v) while the router enforces %q", i, st.SplitTunnel, st.RulesEnforced, st.Health(), p)
			}
		}
		if err != nil && !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
			t.Fatal(err)
		}
		wantSplitTunnel(t, b.node, "domestic-direct")
	})
}

// A switch the router took isn't shown incomplete for an earlier preset's
// failed layout while its own is laid out, and its success ends that.
func TestASplitTunnelSwitchIsntShownWithAnEarlierFailedLayout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		h := newHeldRouteTable()
		opt := h.opt()
		opt.tuning = func(tu *tuning) { tu.retryAfter = time.Hour } // only the switch enforces
		b := startDevice(t, s, reg, true, opt)
		b.tunnel(t, ConnectionRunning)
		h.fail.Store(true)
		if err := b.node.SetSplitTunnel(context.Background(), "domestic-direct"); !errors.Is(err, ErrSplitTunnelIncomplete) {
			t.Fatalf("got %v, want ErrSplitTunnelIncomplete", err)
		}
		h.fail.Store(false)
		shown, err := switchHeld(t, b, h, "off")
		for i, st := range shown {
			if st.SplitTunnel == "off" && (st.RulesIncomplete || slices.Contains(st.Health().Problems, ProblemSplitTunnelIncomplete)) {
				t.Errorf("enforce %d: the switch shown incomplete: status %+v, health %+v", i, st, st.Health())
			}
		}
		if err != nil && !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
			t.Fatal(err)
		}
		wantSplitTunnel(t, b.node, "off")
		if st := b.node.Status(); st.RulesIncomplete || st.Retrying {
			t.Fatalf("status %+v", st)
		}
	})
}

// A caller whose ctx ends after the node took its request hears what
// happened, not its ctx's error.
func TestASplitTunnelCallerThatGivesUpAfterTheTakeHearsTheOutcome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		h := newHeldRouteTable()
		b := startDevice(t, s, reg, true, h.opt())
		b.linked(t)
		synctest.Wait() // a link event during the hold waits on the engine's lock, and the clock with it
		h.hold.Store(true)
		ctx, cancel := context.WithCancel(context.Background())
		set := make(chan error, 1)
		go func() { set <- b.node.SetSplitTunnel(ctx, "domestic-direct") }()
		<-h.entered
		cancel()
		// Time for a caller that wrongly waits on its ctx to see it end
		// while the reply can't have come yet.
		bubble.Pass(time.Second)
		h.hold.Store(false)
		h.release <- struct{}{}
		if err := <-set; err != nil && !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
			t.Fatalf("got %v, want the outcome", err)
		}
		wantSplitTunnel(t, b.node, "domestic-direct")
	})
}

// A second SetSplitTunnel waits for the first only as long as its ctx
// lets it, and changes nothing.
func TestASecondSplitTunnelCallGivesUpOnItsCtx(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		h := newHeldRouteTable()
		b := startDevice(t, s, reg, true, h.opt())
		b.linked(t)
		synctest.Wait() // a link event during the hold waits on the engine's lock, and the clock with it
		h.hold.Store(true)
		first := make(chan error, 1)
		go func() { first <- b.node.SetSplitTunnel(context.Background(), "domestic-direct") }()
		<-h.entered
		second := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			second <- b.node.SetSplitTunnel(ctx, "off")
		}()
		select {
		case err := <-second:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("second: got %v, want its ctx's error", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the second call outwaited its ctx")
		}
		h.hold.Store(false)
		h.release <- struct{}{}
		if err := <-first; err != nil && !errors.Is(err, rules.ErrSplitTunnelUnavailable) {
			t.Fatal(err)
		}
		wantSplitTunnel(t, b.node, "domestic-direct")
	})
}

// wantSplitTunnel fails t unless Status, preferences.pb and, while it runs, the
// data plane all say want.
func wantSplitTunnel(t *testing.T, n *Node, want string) {
	t.Helper()
	st := n.Status()
	if st.SplitTunnel != want {
		t.Errorf("status shows %q, want %q", st.SplitTunnel, want)
	}
	if st.DataPlane != nil && st.DataPlane.Rules.SplitTunnel.String() != want {
		t.Errorf("the data plane enforces %q, want %q", st.DataPlane.Rules.SplitTunnel, want)
	}
	if stored := domain.Settle(storedChoices(t, n.cfg), domain.Choices{}, domain.Choices{}).Rules.SplitTunnel.String(); stored != want {
		t.Errorf("preferences.pb holds %q, want %q", stored, want)
	}
}

func TestADeviceStartingDisconnectedNeedsTheAPI(t *testing.T) {
	s := newTestSpace(t)
	cfg := testConfig(s.nodeDir(t, s.b, 1))
	cfg.Connect, cfg.APISocket = false, ""
	if _, err := Prepare(cfg, Logs{}, testPlatform()); err == nil || !strings.Contains(err.Error(), "local API") {
		t.Fatalf("got %v", err)
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("Check took it")
	}
	cfg.APISocket = "/run/x/api.sock"
	if _, err := Prepare(cfg, Logs{}, testPlatform()); err != nil {
		t.Fatal(err)
	}
}

// hostTouches counts what a node does to its host's network through the
// platform: TUNs, configurators, route tables, resolver configuration
// and the clean-ups of a crashed run's.
type hostTouches struct{ n atomic.Int32 }

func (h *hostTouches) count(plat *Platform) {
	tun, cfg, table := plat.NewTUN, plat.NewConfigurator, plat.NewRouteTable
	plat.NewTUN = func(name string, mtu int) (wgtun.Device, error) { h.n.Add(1); return tun(name, mtu) }
	plat.NewConfigurator = func(o netcfg.Owner) (netcfg.Configurator, error) { h.n.Add(1); return cfg(o) }
	plat.NewRouteTable = func(l *slog.Logger, g routetable.Guard) (RouteEnforcer, error) { h.n.Add(1); return table(l, g) }
	plat.ClearConfig = func(netcfg.Owner) error { h.n.Add(1); return nil }
	plat.ClearRouteTable = func(routetable.Guard) error { h.n.Add(1); return nil }
	plat.SetSystemDNS = func(dns.SystemConfig) (dns.System, error) { h.n.Add(1); return nil, errors.New("not here") }
	plat.RestoreDNS = func() error { h.n.Add(1); return nil }
}

// On the built-in defaults, a node whose map turns on ingress and egress, with a
// listener, doesn't run closed off, so it runs nothing of that map (PRD A4): it opens no listener, so the
// device that links to it gets no link and nothing is relayed or
// forwarded, and it leaves the host alone: no TUN, route, resolver or
// clean-up. Its status and log say why and what to set.
func TestANodeAskedToServeWithoutIsolationRunsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		net, reg := memoryRegistry(t)
		var host hostTouches
		a := startDevice(t, s, reg, true, deviceOpt{prepare: func(c *Config, plat *Platform) {
			dir := s.nodeDir(t, s.a, 1)
			writeFile(t, located(dir).MapPath(), s.buildEditing(t, 1, s.a, func(sec *netmap.Section) { sec.Node.Egress = true }), 0o600)
			loaded := DefaultConfig()
			at := located(dir)
			loaded.ConfigPath, loaded.NoConfig = at.ConfigPath, true
			if err := ApplySettings(&loaded, configFlags(t)); err != nil {
				t.Fatal(err)
			}
			c.DataDir, c.Isolation = at.DataDir, loaded.Isolation
			host.count(plat)
		}})
		var st Status
		soon(t, func() bool { st = a.node.Status(); return st.IsolationMismatch })
		if h := st.Health(); st.ClosedOff() || st.DataPlane != nil || st.Listeners != 0 || st.Removed ||
			h.Level != HealthDown || !slices.Equal(h.Problems, []Problem{ProblemIsolationMismatch}) {
			t.Fatalf("status %+v, health %+v", st, h)
		}
		soon(t, func() bool { return strings.Contains(a.log.String(), `in config.json and restart`) })
		if _, err := net.Dial(context.Background(), s.listen.String(), transport.DialConfig{Credential: s.secret}); err == nil ||
			!strings.Contains(err.Error(), "connection refused") {
			t.Fatalf("its listener: %v", err)
		}

		b := startNode(t, reg, s.b, s.verified(t, 1))
		soon(t, func() bool { return slices.Contains(b.status().Health().Problems, ProblemNoLinkUp) })
		if dp := b.status().DataPlane; dp == nil || len(dp.Neighbors) != 1 || dp.Neighbors[0].Up {
			t.Fatalf("the device's links: %+v", dp)
		}
		if err := a.node.SetKillSwitch(t.Context(), true); !errors.Is(err, ErrKillSwitchNotEnforced) {
			t.Errorf("the kill switch chosen: %v", err)
		}
		if err := a.node.Disconnect(t.Context()); err != nil {
			t.Error(err)
		}
		a.stop()
		if err := <-a.done; err != nil {
			t.Error(err)
		}
		a.done <- nil // for the cleanup
		if n := host.n.Load(); n != 0 || a.tuns.Load() != 0 {
			t.Fatalf("the host was touched %d times, %d TUNs", n, a.tuns.Load())
		}
	})
}

// A device the map makes a server stops its data plane, as on a removal,
// says so (isolation_mismatch) and what to set, and starts again once the map asks for a device again.
func TestADeviceTheMapMakesAServerStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true)
		b.tunnel(t, ConnectionRunning)
		b.maps <- s.buildBoth(t, 2, bRelays)
		var st Status
		soon(t, func() bool { st = b.node.Status(); return st.IsolationMismatch })
		if h := st.Health(); st.DataPlane != nil || st.Listeners != 0 || st.Connection != ConnectionRemoved || st.MapVersion != 2 ||
			!slices.Equal(h.Problems, []Problem{ProblemIsolationMismatch}) {
			t.Fatalf("status %+v, health %+v", st, h)
		}
		if !strings.Contains(b.log.String(), `in config.json and restart`) {
			t.Fatalf("log:\n%s", b.log)
		}
		b.maps <- s.build(t, 3)
		st = b.tunnel(t, ConnectionRunning)
		if st.IsolationMismatch || st.DataPlane == nil || slices.Contains(st.Health().Problems, ProblemIsolationMismatch) {
			t.Fatalf("status %+v", st)
		}
	})
}

// A node without isolation that starts on a map asking for what needs it runs once a
// map doesn't, and only then puts back what a crashed run left
// on the host, once: the resolver configuration, and the routing when it
// starts disconnected (connecting takes that over).
func TestADeviceStartedAsAServerRunsOnceTheMapMakesItADevice(t *testing.T) {
	for _, tc := range []struct {
		connect             bool
		want                ConnectionState
		restored, routesCut int32
	}{
		{true, ConnectionRunning, 1, 0},
		{false, ConnectionStopped, 1, 1},
	} {
		t.Run(fmt.Sprint("connect=", tc.connect), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestSpace(t)
				_, reg := memoryRegistry(t)
				startNode(t, reg, s.a, s.verified(t, 1))
				var restored, overlayCut, tableCut atomic.Int32
				b := startDevice(t, s, reg, tc.connect, deviceOpt{prepare: func(c *Config, plat *Platform) {
					writeFile(t, c.MapPath(), s.buildBoth(t, 1, func(a, b *netmap.Section) {
						bRelays(a, b)
					}), 0o600)
					plat.RestoreDNS = func() error { restored.Add(1); return nil }
					plat.ClearConfig = func(o netcfg.Owner) error {
						if o == netcfg.OwnerOverlay {
							overlayCut.Add(1)
						}
						return nil
					}
					plat.ClearRouteTable = func(routetable.Guard) error { tableCut.Add(1); return nil }
				}})
				soon(t, func() bool { return b.node.Status().IsolationMismatch })
				if n := restored.Load() + overlayCut.Load() + tableCut.Load(); n != 0 {
					t.Fatalf("the host was touched %d times while mismatched", n)
				}

				b.maps <- s.build(t, 2)
				var st Status
				soon(t, func() bool { st = b.node.Status(); return st.MapVersion == 2 && st.Connection == tc.want })
				if st.IsolationMismatch || slices.Contains(st.Health().Problems, ProblemIsolationMismatch) {
					t.Fatalf("status %+v", st)
				}
				if tc.connect && st.DataPlane == nil {
					t.Fatalf("no data plane: %+v", st)
				}
				if r, o, rt := restored.Load(), overlayCut.Load(), tableCut.Load(); r != tc.restored || o != tc.routesCut || rt != tc.routesCut {
					t.Fatalf("resolver restored %d times, overlay routes cleared %d, route table %d; want %d, %d, %d",
						r, o, rt, tc.restored, tc.routesCut, tc.routesCut)
				}
			})
		})
	}
}

// A device that was removed as it started, and whose start then fails once a map has it
// again, tries on behind its kill switch, as one removed while it ran does.
func TestAFailedStartOnceTheMapHasTheDeviceIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &memKillSwitches{}
		b := startDevice(t, s, reg, true, withKillSwitch(host, func(c *Config) {
			c.Defaults.KillSwitch = new(true)
			writeFile(t, c.MapPath(), s.buildWithout(t, 1, s.b), 0o600)
		}))
		b.tunnel(t, ConnectionRemoved)
		b.failTUN <- struct{}{}
		b.maps <- s.build(t, 2)
		if st := b.tunnel(t, ConnectionRetrying); !st.Retrying || !st.KillSwitch.Enforced {
			t.Errorf("after the failed start: %+v", st)
		}
		inPlace(t, host, "down")
		b.tunnel(t, ConnectionRunning)
		inPlace(t, host, "up")
	})
}

// A device that starts disconnected (after a crash: `thinkpol up
// -connect=false`) clears what the crashed run left for both of the data
// plane's owners on the host: the route table's and the overlay's, whose
// routes went with the utun but stayed in its record on macOS.
func TestAStartWhileDisconnectedClearsACrashedRunsRoutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		cleared := make(chan netcfg.Owner, 4)
		startDevice(t, s, reg, false, deviceOpt{prepare: func(_ *Config, p *Platform) {
			p.ClearConfig = func(o netcfg.Owner) error { cleared <- o; return nil }
			p.ClearRouteTable = func(routetable.Guard) error { cleared <- netcfg.OwnerRouteTable; return nil }
		}})
		for _, want := range []netcfg.Owner{netcfg.OwnerRouteTable, netcfg.OwnerOverlay} {
			select {
			case got := <-cleared:
				if got != want {
					t.Fatalf("cleared %v, want %v", got, want)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("a disconnected start cleared nothing")
			}
		}
	})
}

// A device whose only exit refuses its dial says no_link_up at once, long
// before the dial timeout: a failed dial is not a dial still waiting for an
// answer. The link coming up clears it.
func TestADialThatFailedIsNoLinkUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		const dialTimeout = time.Minute
		b := startDevice(t, s, reg, true, deviceOpt{tuning: func(t *tuning) { t.path.DialTimeout = dialTimeout }})
		b.tunnel(t, ConnectionRunning)
		var h Health
		soon(t, func() bool { h = b.node.Status().Health(); return slices.Contains(h.Problems, ProblemNoLinkUp) })
		if h.Level != HealthDown {
			t.Fatalf("a dial that failed: health %+v, want down", h)
		}

		startNode(t, reg, s.a, s.verified(t, 1))
		soon(t, func() bool { h = b.node.Status().Health(); return h.Level == HealthOK })
	})
}

// A device with two exits, one linked and one whose dials fail, is
// degraded with neighbor_down, not down: the other exit still answers.
func TestADialThatFailedBesideALinkIsNeighborDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		other := netmap.NodeID{0, 0, 0, 0, 0, 0, 0, 3}
		env := s.buildEditing(t, 1, s.b, func(sec *netmap.Section) {
			sec.Links = append(sec.Links, netmap.Link{Peer: other, Endpoints: []netmap.Endpoint{{
				Transport: memory.Name, Address: netip.MustParseAddrPort("192.0.2.3:4500"), Credential: s.secret}}})
		})
		b := startDevice(t, s, reg, true, deviceOpt{prepare: func(c *Config, _ *Platform) {
			writeFile(t, c.MapPath(), env, 0o600)
		}})
		b.tunnel(t, ConnectionRunning)
		var st Status
		soon(t, func() bool {
			st = b.node.Status()
			return slices.Contains(st.Health().Problems, ProblemNeighborDown)
		})
		if h := st.Health(); h.Level != HealthDegraded || slices.Contains(h.Problems, ProblemNoLinkUp) {
			t.Fatalf("one exit up, one never linked: health %+v, want degraded, neighbor_down", h)
		}
		up, down := 0, 0
		for _, n := range st.DataPlane.Neighbors {
			switch {
			case n.Up:
				up++
			case n.Node == path.NodeID(other) && len(n.Links) == 0:
				down++
			}
		}
		if up != 1 || down != 1 {
			t.Fatalf("neighbors %+v, want the linked exit up and the other listed down with no links", st.DataPlane.Neighbors)
		}
	})
}

// Exits are graded by their WireGuard handshakes: a default exit
// unanswered past the deadline is down, any other exit unanswered is
// degraded, and the deadline runs only while the exit's first hop is up
// and an initiation went out since it came up. The default exits are what
// carries each family's background route.
// A chain has one exit (netmap.Chain), so "none of the default chain's
// exits answers" is that exit unanswered, whatever the others do.
// Each status was read long before it is graded (now is the read), and
// is graded as of its read: what it shows pending for less than the
// deadline then isn't unanswered, however late the grading.
func TestExitsAreGradedByTheirHandshakes(t *testing.T) {
	now := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	const deadline = dataplane.ExitHandshakeDeadline
	var nl, de, relay, dev netmap.NodeID
	nl[0], de[0], relay[0], dev[0] = 1, 2, 3, 4
	upFor := func(n netmap.NodeID, d time.Duration) path.NeighborStatus {
		return path.NeighborStatus{Node: path.NodeID(n), Up: true, UpFor: d}
	}
	downNeighbor := path.NeighborStatus{Node: path.NodeID(nl)}
	pendingFor := func(n, hop netmap.NodeID, d time.Duration) dataplane.PeerStatus {
		return dataplane.PeerStatus{ID: n, Exit: true, FirstHop: hop, HandshakePendingSince: now.Add(-d), FirstInitiationSinceLinkUp: now.Add(-d), LastHandshake: now.Add(-time.Minute)}
	}
	// Pending for an hour, the first initiation since the first hop came
	// up sent d ago; never: none since.
	const never time.Duration = -1
	firstSinceLinkUp := func(n netmap.NodeID, d time.Duration) dataplane.PeerStatus {
		p := pendingFor(n, n, time.Hour)
		p.FirstInitiationSinceLinkUp = time.Time{}
		if d != never {
			p.FirstInitiationSinceLinkUp = now.Add(-d)
		}
		return p
	}
	dead := func(n netmap.NodeID) dataplane.PeerStatus { return pendingFor(n, n, deadline) }
	live := func(n netmap.NodeID) dataplane.PeerStatus {
		return dataplane.PeerStatus{ID: n, Exit: true, FirstHop: n, LastHandshake: now.Add(-time.Second)}
	}
	idle := func(n netmap.NodeID) dataplane.PeerStatus {
		return dataplane.PeerStatus{ID: n, Exit: true, FirstHop: n, LastHandshake: now.Add(-time.Hour)}
	}
	both := []path.NeighborStatus{upFor(nl, time.Hour), upFor(de, time.Hour)}
	exitDown := Health{HealthDown, []Problem{ProblemExitNodeNoHandshake}}
	exitDegraded := Health{HealthDegraded, []Problem{ProblemExitNodeNoHandshake}}
	defNL, defDE := [2]netmap.NodeID{nl, nl}, [2]netmap.NodeID{de, de}
	for _, tc := range []struct {
		name      string
		neighbors []path.NeighborStatus
		peers     []dataplane.PeerStatus
		def       [2]netmap.NodeID // the default exits (IPv4, IPv6); zero: direct
		want      Health
	}{
		{"default direct, a chain's exit dead", both, []dataplane.PeerStatus{dead(nl), live(de)}, [2]netmap.NodeID{}, exitDegraded},
		{"default nl dead, de idle", both, []dataplane.PeerStatus{dead(nl), idle(de)}, defNL, exitDown},
		{"default nl dead, de live", both, []dataplane.PeerStatus{dead(nl), live(de)}, defNL, exitDown},
		{"default nl live, de dead", both, []dataplane.PeerStatus{live(nl), dead(de)}, defNL, exitDegraded},
		{"all live under steady traffic", both, []dataplane.PeerStatus{live(nl), live(de)}, defNL, Health{}},
		{"all idle", both, []dataplane.PeerStatus{idle(nl), idle(de)}, defNL, Health{}},
		{"default nl pending for less than the deadline", both, []dataplane.PeerStatus{pendingFor(nl, nl, deadline-time.Second)}, defNL, Health{}},
		{"default nl pending for a millisecond less than the deadline when read", both, []dataplane.PeerStatus{pendingFor(nl, nl, deadline-time.Millisecond)}, defNL, Health{}},
		{"default nl dead behind a relay", []path.NeighborStatus{upFor(relay, time.Hour)}, []dataplane.PeerStatus{pendingFor(nl, relay, time.Hour)}, defNL, exitDown},
		{"default nl's first hop down: the neighbor's problem only", []path.NeighborStatus{downNeighbor},
			[]dataplane.PeerStatus{{ID: nl, Exit: true, HandshakePendingSince: now.Add(-time.Hour)}}, defNL, Health{HealthDown, []Problem{ProblemNoLinkUp}}},
		{"default nl's first hop down, its last hop kept", []path.NeighborStatus{downNeighbor, upFor(de, time.Hour)},
			[]dataplane.PeerStatus{firstSinceLinkUp(nl, never), live(de)}, defNL, Health{HealthDegraded, []Problem{ProblemNeighborDown}}},
		{"default nl dead behind the only relay, which works", []path.NeighborStatus{upFor(relay, time.Hour)},
			[]dataplane.PeerStatus{pendingFor(nl, netmap.NodeID{}, time.Hour)}, defNL, exitDown},
		{"default nl's first hop back, retried since for less than the deadline", []path.NeighborStatus{upFor(nl, deadline-time.Second)},
			[]dataplane.PeerStatus{firstSinceLinkUp(nl, deadline-2*time.Second)}, defNL, Health{}},
		{"default nl's first hop back, retried since for the deadline", []path.NeighborStatus{upFor(nl, deadline+time.Second)},
			[]dataplane.PeerStatus{firstSinceLinkUp(nl, deadline)}, defNL, exitDown},
		{"default nl's first hop back for long, no initiation since", []path.NeighborStatus{upFor(nl, time.Hour)},
			[]dataplane.PeerStatus{firstSinceLinkUp(nl, never)}, defNL, Health{}},
		{"default nl's first hop back for long, traffic resumed just now", []path.NeighborStatus{upFor(nl, 20*time.Second)},
			[]dataplane.PeerStatus{firstSinceLinkUp(nl, 0)}, defNL, Health{}},
		{"default nl given up on while its first hop stayed up", []path.NeighborStatus{upFor(nl, time.Hour)},
			[]dataplane.PeerStatus{firstSinceLinkUp(nl, time.Hour-time.Second)}, defNL, exitDown},
		{"both families' background through de, de dead, nl idle", both, []dataplane.PeerStatus{idle(nl), dead(de)}, defDE, exitDown},
		{"IPv6's background through de, de dead, nl live", both, []dataplane.PeerStatus{live(nl), dead(de)}, [2]netmap.NodeID{nl, de}, exitDown},
		{"a device peer pending for long", []path.NeighborStatus{upFor(dev, time.Hour)},
			[]dataplane.PeerStatus{{ID: dev, FirstHop: dev, HandshakePendingSince: now.Add(-time.Hour)}}, defNL, Health{}},
	} {
		dp := &dataplane.Status{ReadAt: now, Neighbors: tc.neighbors, Peers: tc.peers, Rules: dataplane.RuleStatus{DefaultExitNodes: tc.def}}
		s := Status{Connection: ConnectionRunning, DataPlane: dp}
		s.ExitNodesUnanswered, s.DefaultExitNodeUnanswered = exitNodeHandshakes(dp, nil, deadline)
		if got := s.Health(); got.Level != tc.want.Level || !slices.Equal(got.Problems, tc.want.Problems) {
			t.Errorf("%s: health %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// A device whose only exit is linked but whose WireGuard doesn't answer
// (the exit's map doesn't list the device) says exit_node_no_handshake once
// traffic to the internet waits past the deadline; the exit taking the
// device into its map, and the handshake that follows, clear it.
func TestAnExitThatNeverHandshakesIsExitNoHandshake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		s.deviceChains, s.serverEgress = []netmap.Chain{{Name: "nl", ExitNode: s.a.ID}}, true
		r, err := netmap.ParseRule("default -> chain:nl")
		if err != nil {
			t.Fatal(err)
		}
		s.deviceRules = []netmap.Rule{r}
		deaf, err := netmap.Verify(s.buildEditing(t, 1, s.a, func(sec *netmap.Section) { sec.Peers = nil }), s.trust())
		if err != nil {
			t.Fatal(err)
		}
		a := startNode(t, reg, s.a, deaf)
		b := startDevice(t, s, reg, true, deviceOpt{tuning: func(t *tuning) { t.exitDeadline = time.Second }})
		b.linked(t)

		b4, _ := overlay(2)
		stop := make(chan struct{})
		defer close(stop)
		go func() {
			for seq := uint16(1); ; seq++ {
				if ch := b.ch.Load(); ch != nil {
					select {
					case ch.Outbound <- packettest.Echo(b4, netip.MustParseAddr("192.0.2.80"), 1, seq, nil):
					case <-stop:
						return
					}
				}
				select {
				case <-time.After(100 * time.Millisecond):
				case <-stop:
					return
				}
			}
		}()
		bubble.Pass(2 * time.Second) // the deadline, from the first packet
		st := b.node.Status()
		if h := st.Health(); !slices.Contains(h.Problems, ProblemExitNodeNoHandshake) || h.Level != HealthDown || slices.Contains(h.Problems, ProblemNoLinkUp) || st.ExitNodesUnanswered != 1 {
			t.Fatalf("the exit linked, its WireGuard deaf: health %+v, status %+v", h, st)
		}

		a.maps <- s.build(t, 2)
		// WireGuard initiates again RekeyTimeout (5 s, and up to a third of
		// one) after the last one.
		bubble.Pass(6 * time.Second)
		// Then a healthy exit under steady traffic isn't flagged over
		// several deadlines.
		for range 40 {
			st = b.node.Status()
			if st.Health().Level != HealthOK || !exitHandshook(st) || st.ExitNodesUnanswered != 0 {
				t.Fatalf("the exit answering under steady traffic: connection %v, %+v, peers %+v", st.Connection, st.Health(), peersOf(st))
			}
			bubble.Pass(100 * time.Millisecond)
		}
	})
}

// An exit still pending when its first hop re-dials, with WireGuard silent
// for longer than the deadline after the link came back, is graded from
// the first initiation sent since: that one isn't unanswered the moment it
// leaves, only once it has gone the deadline without an answer. WireGuard
// retries every RekeyTimeout (5 s) for 90 s after traffic stops, so the
// injected 1 s deadline stands in for 15 s of silence after WireGuard gave
// up.
func TestAnExitPendingAcrossARedialIsGradedFromTheNextInitiation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		net := &severable{memoryNetwork: memory.NewNetwork(memory.Datagram)}
		reg, err := transport.NewRegistry(net)
		if err != nil {
			t.Fatal(err)
		}
		s.deviceChains, s.serverEgress = []netmap.Chain{{Name: "nl", ExitNode: s.a.ID}}, true
		r, err := netmap.ParseRule("default -> chain:nl")
		if err != nil {
			t.Fatal(err)
		}
		s.deviceRules = []netmap.Rule{r}
		deaf, err := netmap.Verify(s.buildEditing(t, 1, s.a, func(sec *netmap.Section) { sec.Peers = nil }), s.trust())
		if err != nil {
			t.Fatal(err)
		}
		startNode(t, reg, s.a, deaf)
		const deadline = time.Second
		b := startDevice(t, s, reg, true, deviceOpt{tuning: func(t *tuning) { t.exitDeadline = deadline }})
		b.linked(t)

		// Traffic until the deaf exit is flagged, then none: WireGuard keeps
		// retrying on its own.
		b4, _ := overlay(2)
		b.ch.Load().Outbound <- packettest.Echo(b4, netip.MustParseAddr("192.0.2.80"), 1, 1, nil)
		soon(t, func() bool { return slices.Contains(b.node.Status().Health().Problems, ProblemExitNodeNoHandshake) })

		// The link drops right after a retry and comes back well before the
		// next one, RekeyTimeout (5 s, and up to a third of one) later.
		const rekey, jitter = 5 * time.Second, 334 * time.Millisecond
		last := func() time.Time { all := initiations(b.log.String()); return all[len(all)-1] }
		bubble.Pass(time.Until(last().Add(rekey + jitter)))
		net.sever(true)
		soon(t, func() bool { return slices.Contains(b.node.Status().Health().Problems, ProblemNoLinkUp) })
		net.sever(false)
		var linkUp time.Time
		soon(t, func() bool {
			for _, n := range neighborsOf(b.node.Status()) {
				if n.Up {
					linkUp = n.UpSince
				}
			}
			return !linkUp.IsZero()
		})

		// Graded from the first initiation since the link came up, never
		// before it has gone the deadline unanswered; the deaf exit then is.
		before := last()
		if before.After(linkUp) {
			t.Fatalf("an initiation at %v, the link up at %v: the trigger wasn't reproduced", before, linkUp)
		}
		unflagged := func(when string) {
			t.Helper()
			if st := b.node.Status(); st.ExitNodesUnanswered != 0 || slices.Contains(st.Health().Problems, ProblemExitNodeNoHandshake) {
				t.Fatalf("flagged %s: %+v, peers %+v", when, st.Health(), peersOf(st))
			}
		}
		bubble.Pass(time.Until(before.Add(rekey - time.Millisecond)))
		if silent := time.Since(linkUp); silent <= deadline {
			t.Fatalf("%v of silence since the link came up, not past the deadline: the trigger wasn't reproduced", silent)
		}
		unflagged("with no initiation since the link came up")
		bubble.Pass(jitter + 2*time.Millisecond)
		sent := last()
		if !sent.After(linkUp) {
			t.Fatalf("no initiation since the link came up at %v", linkUp)
		}
		bubble.Pass(time.Until(sent.Add(deadline - time.Millisecond)))
		unflagged("before the initiation has gone the deadline unanswered")
		bubble.Pass(2 * time.Millisecond)
		if st := b.node.Status(); st.Health().Level != HealthDown || st.ExitNodesUnanswered != 1 {
			t.Fatalf("the deaf exit unanswered past the deadline: %+v, %d unanswered", st.Health(), st.ExitNodesUnanswered)
		}
	})
}

// initiations are the times WireGuard sent a handshake initiation, from
// the node's debug log.
func initiations(log string) []time.Time {
	var out []time.Time
	for line := range strings.Lines(log) {
		if !strings.Contains(line, "Sending handshake initiation") {
			continue
		}
		_, rest, ok := strings.Cut(line, "time=")
		if !ok {
			continue
		}
		v, _, _ := strings.Cut(rest, " ")
		if at, err := time.Parse(time.RFC3339Nano, v); err == nil {
			out = append(out, at)
		}
	}
	return out
}

// neighborsOf returns st's data plane neighbors, none without a data plane.
func neighborsOf(st Status) []path.NeighborStatus {
	if st.DataPlane == nil {
		return nil
	}
	return st.DataPlane.Neighbors
}

// severable is a memory network whose dialed links the test can cut:
// severed, it closes every link dialed through it and refuses new dials.
type severable struct {
	*memoryNetwork
	mu      sync.Mutex
	severed bool
	links   []transport.Link
}

// memoryNetwork lets severable embed memory.Network without its field
// hiding the Network method.
type memoryNetwork = memory.Network

func (n *severable) Dialer() transport.Dialer { return n }

func (n *severable) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	refused := fmt.Errorf("memory: dial %s: severed", endpoint)
	n.mu.Lock()
	severed := n.severed
	n.mu.Unlock()
	if severed {
		return nil, refused
	}
	l, err := n.memoryNetwork.Dial(ctx, endpoint, cfg)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.severed {
		_ = l.Close()
		return nil, refused
	}
	n.links = append(n.links, l)
	return l, nil
}

func (n *severable) sever(on bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.severed = on
	if on {
		for _, l := range n.links {
			_ = l.Close()
		}
		n.links = nil
	}
}

// peersOf returns st's data plane peers, none without a data plane.
func peersOf(st Status) []dataplane.PeerStatus {
	if st.DataPlane == nil {
		return nil
	}
	return st.DataPlane.Peers
}

// exitHandshook reports whether st's data plane has an exit peer and has
// completed a handshake with each, none pending since.
func exitHandshook(st Status) bool {
	if st.DataPlane == nil {
		return false
	}
	exits := 0
	for _, p := range st.DataPlane.Peers {
		if p.Exit {
			if p.LastHandshake.IsZero() || !p.HandshakePendingSince.IsZero() {
				return false
			}
			exits++
		}
	}
	return exits > 0
}
