package agent

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/logring"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// fakeSupervisor records what serverSpaces gives it, failing on demand.
type fakeSupervisor struct {
	mu                    sync.Mutex
	spaces                [][]supervisor.Space
	listeners             [][]supervisor.Listener
	failSpaces, failLists int // calls left to fail
	// listen, if set, opens the listeners in place of failLists.
	listen func([]supervisor.Listener) error
	// egress is what Egress reports; egressSeq, if set, gives one
	// snapshot per read, then egress.
	egress    supervisor.EgressInfo
	egressSeq []supervisor.EgressInfo
	// hold, if set, holds each SetListeners (its listeners still opening)
	// until it gets a value or closes, telling holding (buffered) first.
	hold, holding chan struct{}
	// open is what Listeners reports: the last SetListeners' listeners,
	// or, when it failed, its first servedOnFailure.
	open            []supervisor.ListenerInfo
	servedOnFailure int
}

func (f *fakeSupervisor) Listeners() []supervisor.ListenerInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.open)
}

func (f *fakeSupervisor) Egress() supervisor.EgressInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.egressSeq) > 0 {
		e := f.egressSeq[0]
		f.egressSeq = f.egressSeq[1:]
		return e
	}
	return f.egress
}

func (f *fakeSupervisor) SetSpaces(sp []supervisor.Space) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spaces = append(f.spaces, sp)
	if f.failSpaces > 0 {
		f.failSpaces--
		return errors.New("no veth today")
	}
	return nil
}

func (f *fakeSupervisor) SetListeners(ls []supervisor.Listener) error {
	if f.hold != nil {
		f.holding <- struct{}{}
		<-f.hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listeners = append(f.listeners, ls)
	var err error
	switch {
	case f.listen != nil:
		err = f.listen(ls)
	case f.failLists > 0:
		f.failLists--
		err = errors.New("address in use")
	}
	served := ls
	if err != nil {
		served = ls[:min(f.servedOnFailure, len(ls))]
	}
	f.open = f.open[:0]
	for i, l := range served {
		f.open = append(f.open, supervisor.ListenerInfo{ID: uint32(i + 1), Transport: l.Transport, Address: l.Address})
	}
	return err
}

func (f *fakeSupervisor) last() ([]supervisor.Space, []supervisor.Listener, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var sp []supervisor.Space
	var ls []supervisor.Listener
	if n := len(f.spaces); n > 0 {
		sp = f.spaces[n-1]
	}
	if n := len(f.listeners); n > 0 {
		ls = f.listeners[n-1]
	}
	return sp, ls, len(f.spaces)
}

type runningServer struct {
	sup    *fakeSupervisor
	log    *logring.Ring
	report report
	maps   chan []byte
	done   chan error
	stop   context.CancelFunc
}

// served waits until the status says the server serves map version:
// nothing to retry.
func (r *runningServer) served(t *testing.T, version uint64) {
	t.Helper()
	soon(t, func() bool { st := r.report.status(); return st.MapVersion == version && !st.Retrying })
}

// runServerSpaces serves s's map at version 1, its section changed by
// edits first.
func runServerSpaces(t *testing.T, s *testSpace, sup *fakeSupervisor, edits ...func(*netmap.Section)) *runningServer {
	return runServerSpacesIn(t, s, sup, nil, edits...)
}

// runServerSpacesIn is runServerSpaces with the serverSpaces built by tweak (the
// node's wiring under test) before it runs.
func runServerSpacesIn(t *testing.T, s *testSpace, sup *fakeSupervisor, tweak func(*serverSpaces), edits ...func(*netmap.Section)) *runningServer {
	t.Helper()
	_, reg := memoryRegistry(t)
	r := &runningServer{sup: sup, log: logring.New(1 << 20), maps: make(chan []byte, 1), done: make(chan error, 1)}
	m := s.verified(t, 1)
	ss := &serverSpaces{
		sup: sup, reg: reg, trust: s.trust(), retryAfter: testRetry,
		report: &r.report, keys: s.a, allowed: everything,
	}
	ss.log = slog.New(slog.NewTextHandler(r.log, nil))
	ss.maps = &usecases.MapCommands{Member: membershipOf(t, m, s.a, true, everything, edits...), Conn: domain.NewConnection(true, false), Report: ss.report, Log: ss.log}
	if tweak != nil {
		tweak(ss)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.stop = cancel
	go func() { r.done <- ss.run(ctx, r.maps) }()
	t.Cleanup(func() {
		cancel()
		<-r.done
		if t.Failed() {
			t.Logf("log:\n%s", r.log)
		}
	})
	return r
}

func TestServerServesTheSpaceAndItsListeners(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		sup := &fakeSupervisor{}
		runServerSpaces(t, s, sup)
		soon(t, func() bool { _, ls, _ := sup.last(); return ls != nil })
		sp, ls, _ := sup.last()
		if len(sp) != 1 || sp[0].ID != s.id || len(sp[0].Inbound["memory"]) != 1 || len(ls) != 1 || ls[0].Address != s.listen.String() {
			t.Fatalf("spaces %+v, listeners %+v", sp, ls)
		}
		c, err := DecodeWorkerConfig(sp[0].Config)
		if err != nil || !c.sameNode(WorkerConfig{Keys: s.a, Trust: s.trust()}) {
			t.Fatalf("worker config %v, %v", c, err)
		}
	})
}

// A listener and a dial of a program are its own: the supervisor opens no shared
// listener for it and no way out, serves the others, and the worker opens it.
func TestAProgramsListenerIsTheWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		sup := &fakeSupervisor{}
		shared, reg := memoryRegistry(t, program.New("pigeon"))
		var section netmap.Section
		at := netip.MustParseAddrPort("192.0.2.9:7000")
		runServerSpacesIn(t, s, sup, func(ss *serverSpaces) { ss.reg = reg }, func(sec *netmap.Section) {
			sec.Node.Listeners = append(sec.Node.Listeners, netmap.Listener{Transport: "pigeon", Address: at})
			sec.Links = append(sec.Links, netmap.Link{Endpoints: []netmap.Endpoint{{Transport: "pigeon", Address: at}}})
			section = *sec
		})
		soon(t, func() bool { _, ls, _ := sup.last(); return ls != nil })
		sp, ls, _ := sup.last()
		if len(ls) != 1 || ls[0].Transport != shared.Name() {
			t.Errorf("shared listeners %+v", ls)
		}
		for _, d := range sp[0].Dials {
			if d.Address == at {
				t.Errorf("the space may dial %v itself", at)
			}
		}
		own := programInbound{SharedInbound(t.Context(), reg, nil), reg}.Listeners(section)
		if len(own) != 1 || own[0].Transport != "pigeon" {
			t.Errorf("the worker opens %+v", own)
		}
	})
}

// The worker's config carries what workerUpstreams kept: an upstream the
// egress refuses isn't sent to the worker as if it were configured.
func TestTheWorkerConfigCarriesTheUpstreamsTheEgressDidNotRefuse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		sup := &fakeSupervisor{}
		public := netip.MustParseAddrPort("9.9.9.9:53")
		runServerSpacesIn(t, s, sup, func(ss *serverSpaces) {
			ss.dns = true
			ss.dnsUpstreams = []netip.AddrPort{netip.MustParseAddrPort("192.168.1.53:53"), public}
		})
		soon(t, func() bool { sp, _, _ := sup.last(); return len(sp) == 1 })
		sp, _, _ := sup.last()
		c, err := DecodeWorkerConfig(sp[0].Config)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(c.DNSUpstreams, []netip.AddrPort{public}) {
			t.Fatalf("the worker config's upstreams: %v", c.DNSUpstreams)
		}
	})
}

// The worker's config carries the link options and the transport options of
// the node's configuration, reality's coalesce among them, and the
// worker's data plane and engine take the link options from it.
func TestTheWorkerConfigCarriesTheLinksSettings(t *testing.T) {
	s := newTestSpace(t)
	_, reg := memoryRegistry(t)
	redial := map[string]path.LossRedial{"reality": {Off: true, MinWait: 5 * time.Minute, MaxPerHour: 2}}
	defaults := domain.Choices{RedialInterval: new(time.Minute), Links: map[string]netmap.LinkTiming{
		"reality": {WakeupLimit: new(8 * time.Second), IdleCheck: &netmap.IdleCheck{Min: time.Minute, Max: 2 * time.Minute}}}}
	cfg := serverConfig(s.nodeDir(t, s.a, 1))
	cfg.LossRedial, cfg.Defaults = redial, defaults
	cfg.Allowed.Transports = []string{memory.Name, "reality", "udp"}
	// The map's stand for what config.json leaves out, but a member's.
	five := &netmap.IdleCheck{Min: 5 * time.Second, Max: 5 * time.Second}
	writeFile(t, cfg.MapPath(), s.buildEditing(t, 1, s.a, func(a *netmap.Section) {
		a.Node.Defaults = netmap.Defaults{SplitTunnel: netmap.SplitTunnelOff, Links: map[string]netmap.LinkTiming{"udp": {IdleCheck: five}, "reality": {IdleCheck: five}}}
	}), 0o600)
	cfg.TransportOptions = map[string]json.RawMessage{"reality": json.RawMessage(`{"coalesce":true}`), "udp": json.RawMessage(`{"max_send_mtu":1400}`)}
	n, err := Prepare(cfg, Logs{}, testPlatform())
	if err != nil {
		t.Fatal(err)
	}
	sup := &fakeSupervisor{}
	if err := n.serverSpaces(sup, reg).apply(); err != nil {
		t.Fatal(err)
	}
	sp, _, _ := sup.last()
	if len(sp) != 1 {
		t.Fatalf("%d spaces", len(sp))
	}
	c, err := DecodeWorkerConfig(sp[0].Config)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.TransportOptions, cfg.TransportOptions) {
		t.Fatalf("the worker config's transport options %q", c.TransportOptions)
	}
	dp := workerDataPlane(DataPlane{}, c, slog.New(slog.DiscardHandler), worker.NewSeeds(), nil, testWays())
	dp.membership = n.Member
	r := &runner{}
	if err := r.init(dp); err != nil {
		t.Fatal(err)
	}
	got := r.engineConfig(startPorts{}, nil).Path
	want := map[string]path.LinkOptions{"reality": {WakeupLimit: new(8 * time.Second), IdleCheck: &path.Range{Min: time.Minute, Max: 2 * time.Minute}, LossRedial: redial["reality"]},
		"udp": {IdleCheck: &path.Range{Min: five.Min, Max: five.Max}}}
	if !reflect.DeepEqual(got.Links, want) || got.RedialInterval != time.Minute {
		t.Fatalf("the engine's link options %+v, redial interval %v", got.Links, got.RedialInterval)
	}
	if r.settings.Rules.SplitTunnel != rules.SplitTunnelSpace {
		t.Error("a node with no member took a member's default")
	}
	st := n.Status()
	if want := (map[string]domain.Source{"link_redial_interval_ms": domain.FromConfig, "transports.reality.wakeup_limit_seconds": domain.FromConfig,
		"transports.reality.idle_check": domain.FromConfig, "transports.udp.idle_check": domain.FromSpace}); !maps.Equal(st.Sources, want) {
		t.Errorf("sources %v, want %v", st.Sources, want)
	}
	if want := []Rejected{{What: "split_tunnel", Why: domain.DefaultNotUsable}}; !slices.Equal(st.Rejected, want) || !slices.Contains(st.Health().Problems, ProblemDefaultNotUsable) {
		t.Errorf("rejected %v, health %v", st.Rejected, st.Health())
	}
}

// With ingress off, the inbound table the supervisor authenticates against
// holds no device's link, even one the section lists (which no map Build
// makes has); with ingress on, the next map lets the device in.
func TestServerWithIngressOffAcceptsNoDevice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		sup := &fakeSupervisor{}
		r := runServerSpaces(t, s, sup, func(sec *netmap.Section) { sec.Node.Ingress = false })
		r.served(t, 1)
		if sp, _, _ := sup.last(); len(sp) != 1 || len(sp[0].Inbound["memory"]) != 0 {
			t.Fatalf("spaces %+v: the device's link is accepted", sp)
		}
		if !strings.Contains(r.log.String(), "inbound_skipped=1 ingress=off relay=off egress=off") {
			t.Fatalf("log:\n%s", r.log)
		}

		r.maps <- s.build(t, 2)
		r.served(t, 2)
		if sp, _, _ := sup.last(); len(sp) != 1 || len(sp[0].Inbound["memory"]) != 1 {
			t.Fatalf("spaces %+v: the device's link is refused with ingress on", sp)
		}
	})
}

// A server's status reads serving, and its "map applied" line comes, only
// once its first serve has ended, every listener serving; a later map's
// version shows, and its line comes, only once it is served alike.
func TestServerSaysAppliedOnceItsListenersServe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		sup := &fakeSupervisor{hold: make(chan struct{}), holding: make(chan struct{}, 8)}
		r := runServerSpacesIn(t, s, sup, func(ss *serverSpaces) {
			// As New makes it: the map read from disk.
			ss.report.isolation, ss.report.version = supervisor.IsolationContainer, 1
		})
		t.Cleanup(func() { close(sup.hold) }) // before the server's: it may be held
		applied := func(version int) bool {
			return regexp.MustCompile(fmt.Sprintf(`(?m)msg="map applied" version=%d( |$)`, version)).MatchString(r.log.String())
		}
		<-sup.holding
		bubble.Pass(time.Second) // nothing may show it meanwhile
		if st := r.report.status(); st.Connection != ConnectionStarting || applied(1) {
			t.Fatalf("while the listeners open: tunnel %v, want %v, and no map applied line; log:\n%s", st.Connection, ConnectionStarting, r.log)
		}
		if h := r.report.status().Health(); !slices.Contains(h.Problems, ProblemStarting) {
			t.Fatalf("health while the listeners open: %+v, want %q among its problems", h, ProblemStarting)
		}
		sup.hold <- struct{}{}
		soon(t, func() bool { st := r.report.status(); return st.Connection == ConnectionServing && !st.Retrying })
		if !applied(1) {
			t.Fatalf("no map applied line for version 1 once served; log:\n%s", r.log)
		}

		r.maps <- s.build(t, 2)
		<-sup.holding
		bubble.Pass(time.Second)
		if st := r.report.status(); st.MapVersion != 1 || applied(2) {
			t.Fatalf("while map 2's listeners open: version %d, want 1, and no map applied line for 2; log:\n%s", st.MapVersion, r.log)
		}
		sup.hold <- struct{}{}
		r.served(t, 2)
		if !applied(2) {
			t.Fatalf("no map applied line for version 2 once served; log:\n%s", r.log)
		}
	})
}

// statusReads waits until r's status is want's (Tunnel, Retrying,
// MapVersion, Removed) with the health level and problems given.
func (r *runningServer) statusReads(t *testing.T, what string, want Status, level HealthLevel, problems ...Problem) {
	t.Helper()
	var st Status
	var h Health
	if within(func() bool {
		st = r.report.status()
		h = st.Health()
		return st.Connection == want.Connection && st.Retrying == want.Retrying && st.MapVersion == want.MapVersion && st.Removed == want.Removed &&
			h.Level == level && slices.Equal(h.Problems, problems)
	}) {
		return
	}
	t.Fatalf("%s: connection %v, retrying %v, version %d, removed %v, health %v %v; want %v, %v, %d, %v, %v %v",
		what, st.Connection, st.Retrying, st.MapVersion, st.Removed, h.Level, h.Problems,
		want.Connection, want.Retrying, want.MapVersion, want.Removed, level, problems)
}

// A running server reads serving while at least one of its map's
// listeners serves (others failing: retrying, degraded), connecting while
// none does (first apply, a later map, removal), and disconnected once it
// stopped.
func TestServerConnectionSaysWhetherItsListenersServe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		second := func(sec *netmap.Section) {
			sec.Node.Listeners = append(sec.Node.Listeners, netmap.Listener{Transport: "memory", Address: netip.MustParseAddrPort("192.0.2.1:4501")})
		}
		sup := &fakeSupervisor{failLists: 1}
		retry := make(chan time.Time)
		r := runServerSpacesIn(t, s, sup, func(ss *serverSpaces) {
			ss.report.isolation = supervisor.IsolationContainer
			ss.after = func(time.Duration) <-chan time.Time { return retry }
		}, second)
		failNext := func(served int) {
			sup.mu.Lock()
			defer sup.mu.Unlock()
			sup.failLists, sup.servedOnFailure = 1, served
		}
		r.statusReads(t, "every listener failed at the start", Status{Connection: ConnectionRetrying, Retrying: true, MapVersion: 1}, HealthDown, ProblemRetrying)
		retry <- time.Now()
		r.statusReads(t, "retried, all serving", Status{Connection: ConnectionServing, MapVersion: 1}, HealthOK)

		failNext(1)
		r.maps <- s.buildEditing(t, 2, s.a, second)
		r.statusReads(t, "one of map 2's listeners failed", Status{Connection: ConnectionServing, Retrying: true, MapVersion: 2}, HealthDegraded, ProblemRetrying)
		retry <- time.Now()
		r.statusReads(t, "map 2 retried", Status{Connection: ConnectionServing, MapVersion: 2}, HealthOK)

		failNext(0)
		r.maps <- s.buildEditing(t, 3, s.a, second)
		r.statusReads(t, "every listener of map 3 failed", Status{Connection: ConnectionRetrying, Retrying: true, MapVersion: 3}, HealthDown, ProblemRetrying)
		retry <- time.Now()
		r.statusReads(t, "map 3 retried", Status{Connection: ConnectionServing, MapVersion: 3}, HealthOK)

		r.maps <- s.buildWithout(t, 4, s.a)
		r.statusReads(t, "out of its space", Status{Connection: ConnectionRemoved, MapVersion: 4, Removed: true}, HealthDown, ProblemRemoved)

		r.stop()
		err := <-r.done
		r.done <- err // for the cleanup
		r.statusReads(t, "stopped", Status{Connection: ConnectionStopped, MapVersion: 4, Removed: true}, HealthDown, ProblemRemoved, ProblemStopped)
	})
}

// Listeners that fail at the start are retried; the node runs on.
func TestServerRetriesListenersThatFailAtTheStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		sup := &fakeSupervisor{failLists: 1}
		r := runServerSpaces(t, s, sup)
		// The failed SetListeners and the retry that served the map.
		soon(t, func() bool {
			sup.mu.Lock()
			defer sup.mu.Unlock()
			return len(sup.listeners) == 2
		})
		r.served(t, 1)
		if strings.Count(r.log.String(), "opening listeners failed, retrying") != 1 {
			t.Fatalf("log:\n%s", r.log)
		}
		select {
		case err := <-r.done:
			t.Fatalf("stopped: %v", err)
		default:
		}
	})
}

func TestServerFailsWhenItCantServeItsSpace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		r := runServerSpaces(t, s, &fakeSupervisor{failSpaces: 1})
		select {
		case err := <-r.done:
			if err == nil || !strings.Contains(err.Error(), "no veth today") {
				t.Fatalf("got %v", err)
			}
			r.done <- err // for the cleanup
		case <-time.After(5 * time.Second):
			t.Fatal("it runs on without its space")
		}
	})
}

func TestServerRetriesAFailedMap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		sup := &fakeSupervisor{}
		r := runServerSpaces(t, s, sup)
		soon(t, func() bool { _, _, n := sup.last(); return n == 1 })
		sup.mu.Lock()
		sup.failSpaces = 1
		sup.mu.Unlock()
		r.maps <- s.build(t, 2)
		// Seen once retried: serving it failed first.
		r.served(t, 2)
		_, _, n := sup.last()
		if n != 3 {
			t.Fatalf("%d SetSpaces calls, want the first, the failed one and the retry", n)
		}
	})
}

// The "map applied" line's egress is read again once SetSpaces has found
// the uplink again and built the tables on it, so a first read that found
// none doesn't warn about an uplink the tables carry, and the line says
// what they forward. The worker config's upstream order keeps the read
// taken before SetSpaces: it is built before then (here the first says
// IPv6, the second IPv4).
func TestTheEgressLineSaysWhatTheTablesEnforce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		sup := &fakeSupervisor{egressSeq: []supervisor.EgressInfo{
			{Uplink: "eth0", IPv6: true}, {Uplink: "eth9", IPv4: true},
		}}
		r := runServerSpacesIn(t, s, sup, func(ss *serverSpaces) { ss.dns = true },
			func(sec *netmap.Section) { sec.Node.Egress = true })
		soon(t, func() bool {
			return logMatches(r.log.String(), `msg="map applied" .*uplink=eth9 .*egress_ipv4=on .*egress_ipv6=off`)
		})
		// The config's order keeps the first read's family.
		sp, _, _ := sup.last()
		c, err := DecodeWorkerConfig(sp[0].Config)
		if err != nil {
			t.Fatal(err)
		}
		if len(c.DNSUpstreams) == 0 || c.DNSUpstreams[0] != netip.MustParseAddrPort("[2620:fe::fe]:53") {
			t.Fatalf("the defaults follow the first read's family: %v", c.DNSUpstreams)
		}
	})
}

// A first read that finds no uplink doesn't warn when SetSpaces' own
// probe finds one: the line says the uplink the tables were built on.
func TestAnUplinkFoundBySetSpacesIsNotWarnedAbout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		sup := &fakeSupervisor{egressSeq: []supervisor.EgressInfo{
			{Err: supervisor.EgressNoDefaultRoute}, {Uplink: "eth9", IPv4: true},
		}}
		r := runServerSpacesIn(t, s, sup, func(ss *serverSpaces) { ss.dns = true },
			func(sec *netmap.Section) { sec.Node.Egress = true })
		r.served(t, 1)
		if !logMatches(r.log.String(), `msg="map applied" .*uplink=eth9 `) {
			t.Errorf("the map applied line doesn't name the tables' uplink:\n%s", r.log.String())
		}
		if strings.Contains(r.log.String(), "has no uplink") {
			t.Errorf("the node was warned about an uplink the tables carry:\n%s", r.log.String())
		}
	})
}

func TestServerStopsTheSpaceWhileRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		sup := &fakeSupervisor{}
		heard := newHeardEvents(t)
		r := runServerSpacesIn(t, s, sup, func(ss *serverSpaces) { ss.events = heard.add })
		soon(t, func() bool { _, _, n := sup.last(); return n == 1 })
		r.maps <- s.buildWithout(t, 2, s.a)
		soon(t, func() bool { _, _, n := sup.last(); return n == 2 })
		if sp, ls, _ := sup.last(); len(sp) != 0 || len(ls) != 0 {
			t.Fatalf("still serving %+v on %+v", sp, ls)
		}
		r.maps <- s.build(t, 3)
		heard.are(t, Event{EventRemovedFromSpace, 2}, Event{EventBackInSpace, 3})
		soon(t, func() bool { sp, _, _ := sup.last(); return len(sp) == 1 })
	})
}

// Removing the node from its space clears the refused upstreams together
// with the record of having logged them: rejoining with the same refused
// set warns about them again.
func TestRejoiningTheSpaceLogsTheRefusedUpstreamsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		sup := &fakeSupervisor{}
		r := runServerSpacesIn(t, s, sup, func(ss *serverSpaces) {
			ss.dns = true
			ss.dnsUpstreams = []netip.AddrPort{netip.MustParseAddrPort("192.168.1.53:53")}
		}, func(sec *netmap.Section) { sec.Node.Egress = true })
		soon(t, func() bool { _, _, n := sup.last(); return n == 1 })
		if n := strings.Count(r.log.String(), "refuses the upstream"); n != 1 {
			t.Fatalf("the refused upstream was logged %d times, want once", n)
		}
		r.maps <- s.buildWithout(t, 2, s.a)
		soon(t, func() bool { _, _, n := sup.last(); return n == 2 })
		r.maps <- s.buildEditing(t, 3, s.a, func(sec *netmap.Section) { sec.Node.Egress = true })
		r.served(t, 3)
		if n := strings.Count(r.log.String(), "refuses the upstream"); n != 2 {
			t.Errorf("after rejoining the refused upstream was logged %d times, want twice", n)
		}
	})
}

// fakeSession is a worker's view of its supervisor, for ServeSpace.
type fakeSession struct {
	worker.Session
	config    chan []byte
	listeners chan []worker.SharedListener
}

func newFakeSession(space netmap.SpaceID) *fakeSession {
	f := &fakeSession{config: make(chan []byte, 1), listeners: make(chan []worker.SharedListener, 1)}
	f.Session = worker.Session{Space: space, Config: f.config, Listeners: f.listeners, SharedCounters: make(chan ipc.SharedCounters)}
	return f
}

func (s *testSpace) workerConfig(t *testing.T, keys NodeKeys, version uint64) []byte {
	t.Helper()
	b, err := WorkerConfig{Keys: keys, Trust: s.trust(), Allowed: everything, Map: s.build(t, version)}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// dnsWorkerConfig is workerConfig with the space's resolver on, and no
// upstream: a worker's resolver then has none to ask. With ups, they are
// the resolver's.
func (s *testSpace) dnsWorkerConfig(t *testing.T, keys NodeKeys, version uint64, ups ...netip.AddrPort) []byte {
	t.Helper()
	b, err := WorkerConfig{Keys: keys, Trust: s.trust(), Allowed: everything, Map: s.build(t, version), DNS: true, DNSUpstreams: ups}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestServeSpace(t *testing.T) {
	serve := func(t *testing.T, sess *fakeSession) (*runningNode, func() error) {
		n := newRunningNode()
		t.Cleanup(n.stop)
		_, reg := memoryRegistry(t)
		base := n.dataPlane(t, reg, NodeKeys{}, nil)
		done := make(chan error, 1)
		go func() {
			done <- serveSpace(slog.New(slog.NewTextHandler(n.log, &slog.HandlerOptions{Level: slog.LevelDebug})), base)(n.ctx, sess.Session)
		}()
		return n, func() error {
			select {
			case err := <-done:
				return err
			case <-time.After(10 * time.Second):
				n.stop()
				t.Fatalf("still serving:\n%s", n.log)
				return nil
			}
		}
	}

	t.Run("later configs reach the data plane", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newTestSpace(t)
			sess := newFakeSession(s.id)
			sess.config <- s.workerConfig(t, s.a, 1)
			n, wait := serve(t, sess)
			n.applied(t, 1)
			sess.config <- s.workerConfig(t, s.a, 2)
			n.applied(t, 2)
			n.stop()
			if err := wait(); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("it reports its data plane", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newTestSpace(t)
			sess := newFakeSession(s.id)
			sess.config <- s.workerConfig(t, s.a, 1)
			asked, reports := make(chan struct{}), make(chan []byte)
			sess.ReportAsked, sess.Report = asked, func(b []byte) error { reports <- b; return nil }
			n, wait := serve(t, sess)
			n.applied(t, 1)
			asked <- struct{}{}
			sup := stubWorkerReporter{workers: []supervisor.WorkerInfo{{Space: s.id, Ready: true}}, reports: map[netmap.SpaceID][]byte{s.id: <-reports}}
			st := (&report{isolation: supervisor.IsolationContainer, space: s.id, workers: sup}).status()
			if st.DataPlane == nil || st.DataPlane.MTU == 0 || len(st.DataPlane.Peers) != 1 || st.DataPlane.Peers[0].ID != s.b.ID {
				t.Errorf("status %+v, data plane %+v", st, st.DataPlane)
			}
			n.stop()
			if err := wait(); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("another space's config", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newTestSpace(t)
			sess := newFakeSession(netmap.SpaceID{1})
			sess.config <- s.workerConfig(t, s.a, 1)
			_, wait := serve(t, sess)
			if err := wait(); err == nil || !strings.Contains(err.Error(), "sent to the worker of space") {
				t.Fatalf("got %v", err)
			}
		})
	})
	t.Run("other keys later", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newTestSpace(t)
			sess := newFakeSession(s.id)
			sess.config <- s.workerConfig(t, s.a, 1)
			n, wait := serve(t, sess)
			n.applied(t, 1)
			sess.config <- s.workerConfig(t, s.b, 2)
			if err := wait(); err == nil || !strings.Contains(err.Error(), "changed the worker's keys or trust") {
				t.Fatalf("got %v", err)
			}
		})
	})
	t.Run("the worker's resolver is inside a worker", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newTestSpace(t)
			sess := newFakeSession(s.id)
			sess.config <- s.dnsWorkerConfig(t, s.a, 1)
			n := newRunningNode()
			_, reg := memoryRegistry(t)
			asked := false
			base := n.dataPlane(t, reg, NodeKeys{}, nil)
			base.tuning.dnsPort = 5353
			base.Device.SystemUpstreams = func([]netip.Addr) ([]netip.Addr, error) {
				asked = true
				return nil, nil
			}
			done := make(chan error, 1)
			go func() { done <- serveSpace(base.Log, base)(n.ctx, sess.Session) }()
			n.applied(t, 1)
			n.stop()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if asked {
				t.Error("the worker's resolver asked for the host's resolvers")
			}
			// The section allows no egress: not an exit's resolver, so it
			// says this at debug, nothing warned.
			for _, l := range strings.Split(n.log.String(), "\n") {
				if strings.Contains(l, "no upstream to ask: the egress refuses every configured one") && !strings.Contains(l, "level=DEBUG") {
					t.Errorf("a non-exit's resolver warned about its upstreams: %s", l)
				}
			}
			if log := n.log.String(); !strings.Contains(log, "no upstream to ask: the egress refuses every configured one") {
				t.Errorf("the resolver doesn't run as a worker's:\n%s", log)
			}
		})
	})
	// A later config's upstreams reach the worker's running resolver: its
	// answer comes from the new upstream.
	t.Run("a later config's upstreams reach the running resolver", func(t *testing.T) {
		s := newTestSpace(t)
		x := startTestUpstream(t, netip.MustParseAddr("192.0.2.10"))
		y := startTestUpstream(t, netip.MustParseAddr("192.0.2.11"))
		// An exit's section, whose resolver serves; the worker config's
		// upstreams are what the supervisor's egress allowed.
		config := func(version uint64, ups ...netip.AddrPort) []byte {
			b, err := WorkerConfig{Keys: s.a, Trust: s.trust(), Allowed: everything, DNS: true, DNSUpstreams: ups,
				Map: s.buildEditing(t, version, s.a, func(sec *netmap.Section) { sec.Node.Egress = true })}.Encode()
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
		sess := newFakeSession(s.id)
		sess.config <- config(1, x.address)
		n := newRunningNode()
		_, reg := memoryRegistry(t)
		base := n.dataPlane(t, reg, NodeKeys{}, nil)
		base.tuning.dnsPort, base.tuning.dnsListen = freePort(t), netip.MustParseAddr("127.0.0.1")
		running := make(chan struct{}, 1)
		base.events = func(Event) { running <- struct{}{} }
		done := make(chan error, 1)
		go func() { done <- serveSpace(base.Log, base)(n.ctx, sess.Session) }()
		<-running
		if a := askTheResolver(t, base.tuning.dnsPort); a != x.answer {
			t.Fatalf("the resolver's answer came from %v, want the first config's %v", a, x.answer)
		}
		sess.config <- config(2, y.address)
		// Nothing tells when the running resolver took them but its answers.
		for start := time.Now(); askTheResolver(t, base.tuning.dnsPort) != y.answer; {
			if time.Since(start) > 10*time.Second {
				t.Fatal("the resolver never asked the later config's upstream")
			}
		}
		n.stop()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestSharedInbound(t *testing.T) {
	_, reg := memoryRegistry(t)
	updates := make(chan []worker.SharedListener, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in := SharedInbound(ctx, reg, updates)
	if got := in.Listeners(netmap.Section{}); len(got) != 0 {
		t.Fatalf("listeners before any set: %+v", got)
	}
	gone := make(chan struct{})
	close(gone)
	updates <- []worker.SharedListener{{ID: 1, Transport: "memory", Done: gone}, {ID: 2, Transport: "memory", Done: make(chan struct{})}}
	select {
	case <-in.Changed():
	case <-time.After(5 * time.Second):
		t.Fatal("a new set didn't signal Changed")
	}
	got := in.Listeners(netmap.Section{})
	if len(got) != 2 || got[0].Key == got[1].Key {
		t.Fatalf("listeners %+v", got)
	}

	// A listener whose Done is closed is never opened.
	opened := map[string]int{}
	want := []Listener{}
	for _, l := range got {
		want = append(want, Listener{Key: l.Key, Transport: l.Transport, Done: l.Done,
			Open: func(context.Context, transport.Peers) (transport.Listener, error) {
				opened[l.Key]++
				return nil, errors.New("not in this test")
			}})
	}
	ls := &listenerSet{
		peers: func(string) transport.Peers { return transport.NewPeerTable() },
		log:   slog.New(slog.DiscardHandler), retryAfter: time.Hour,
		ended: make(chan struct{}, 1), serving: map[string]*served{}, retryAt: map[string]time.Time{},
	}
	ls.reconcile(context.Background(), want)
	ls.reconcile(context.Background(), want) // the failed one waits for its retry
	if opened[got[0].Key] != 0 || opened[got[1].Key] != 1 {
		t.Fatalf("opened %v", opened)
	}
}

// A listener's settings may hold a private key or a password.
func TestAListenersSettingsAreNotLogged(t *testing.T) {
	_, reg := memoryRegistry(t)
	secret := []byte("a-private-key")
	at := func(name, address string) netmap.Section {
		return netmap.Section{Node: netmap.NodeSettings{Listeners: []netmap.Listener{{Transport: name, Address: netip.MustParseAddrPort(address), Settings: secret}}}}
	}
	var buf bytes.Buffer
	ls := &listenerSet{
		peers: func(string) transport.Peers { return transport.NewPeerTable() },
		serve: func(_ string, l transport.Listener) error {
			if l.Addr().String() == "192.0.2.2:4500" {
				return errors.New("stopped")
			}
			_, _, err := l.Accept(context.Background())
			return err
		},
		log: slog.New(slog.NewTextHandler(&buf, nil)), retryAfter: time.Hour,
		ended: make(chan struct{}, 1), serving: map[string]*served{}, retryAt: map[string]time.Time{},
	}
	in := DirectInbound(reg)
	ls.reconcile(context.Background(), in.Listeners(at("unknown", "192.0.2.1:4500")))
	ls.reconcile(context.Background(), in.Listeners(at("memory", "192.0.2.2:4500")))
	<-ls.ended
	ls.reconcile(context.Background(), in.Listeners(at("memory", "192.0.2.3:4500")))
	ls.reconcile(context.Background(), nil)
	out := buf.String()
	for _, address := range []string{"192.0.2.1:4500", "192.0.2.2:4500", "192.0.2.3:4500"} { // failed, stopped, closed
		if !strings.Contains(out, address) {
			t.Errorf("%s isn't in the log", address)
		}
	}
	if strings.Contains(out, string(secret)) || strings.Contains(out, hex.EncodeToString(secret)) {
		t.Errorf("the settings are in the log:\n%s", out)
	}
}

func TestOnlyTheOwnersWorkerOutputIsCopied(t *testing.T) {
	var buf bytes.Buffer
	own, guest := netmap.SpaceID{1}, netmap.SpaceID{2}
	output := ownerOutput(own, &workerOutput{w: &buf})
	if output(guest) != nil {
		t.Fatal("a guest space's worker output is copied into the node's log")
	}
	w := output(own)
	_, _ = w.Write([]byte("evil \x1b[2J\x07 tab\there \x7f c1 \u009b bidi \u202e\u2066 bad \xff\xc3 ok é\n"))
	want := "worker space=" + own.String() + ` evil \x1b[2J\x07 tab` + "\there " + `\x7f c1 \u009b bidi \u202e\u2066 bad \xff\xc3 ok ` + "é\n"
	if got := buf.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A server allowing egress grants its space both families; the log says
// what the node's uplink gives it. Where its links go are dials either way, and one
// by the egress interface only where there is one.
func TestServerEgressAndDials(t *testing.T) {
	other, byExit := netip.MustParseAddrPort("198.51.100.7:4500"), netip.MustParseAddrPort("198.51.100.9:4500")
	withLinks := func(sec *netmap.Section) {
		sec.Links = []netmap.Link{{Peer: netmap.NodeID{9}, Endpoints: []netmap.Endpoint{
			{Transport: "memory", Address: other, Credential: []byte("x")},
			{Transport: "memory", Address: byExit, Credential: []byte("x"), ByEgressInterface: true},
		}}}
	}
	for _, tc := range []struct {
		name    string
		egress  bool
		info    supervisor.EgressInfo
		want    supervisor.EgressGrant
		wantLog string
	}{
		{"egress on", true, supervisor.EgressInfo{Uplink: "eth9", IPv4: true},
			supervisor.EgressGrant{IPv4: true, IPv6: true}, "egress=on uplink=eth9 egress_ipv4=on egress_ipv6=off"},
		{"no uplink", true, supervisor.EgressInfo{Err: supervisor.EgressNoDefaultRoute},
			supervisor.EgressGrant{IPv4: true, IPv6: true}, "egress=on uplink=none"},
		{"egress off", false, supervisor.EgressInfo{Uplink: "eth9", IPv4: true},
			supervisor.EgressGrant{}, "egress=off blobs="},
		{"an egress interface", true, supervisor.EgressInfo{Interface: "wg0", Uplink: "eth9", IPv4: true},
			supervisor.EgressGrant{IPv4: true, IPv6: true}, "egress=on"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestSpace(t)
				sup := &fakeSupervisor{egress: tc.info}
				egressInterface := tc.info.Interface != ""
				r := runServerSpacesIn(t, s, sup, func(ss *serverSpaces) { ss.egressInterface = egressInterface }, withLinks, func(sec *netmap.Section) { sec.Node.Egress = tc.egress })
				r.served(t, 1)
				sp, _, _ := sup.last()
				want := []supervisor.Dial{{Address: other, Network: "udp"}}
				if egressInterface {
					want = append(want, supervisor.Dial{Address: byExit, Network: "udp", ByEgressInterface: true})
				}
				if len(sp) != 1 || sp[0].Egress != tc.want || !slices.Equal(sp[0].Dials, want) {
					t.Fatalf("spaces %+v", sp)
				}
				if !regexp.MustCompile(tc.wantLog).MatchString(r.log.String()) {
					t.Fatalf("log, want %q:\n%s", tc.wantLog, r.log)
				}
			})
		})
	}
}

// The "map applied" line names every switch a section turns on,
// relay included.
func TestMapAppliedLogsTheServersRoles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		r := runServerSpaces(t, s, &fakeSupervisor{}, func(sec *netmap.Section) {
			sec.Node.Ingress, sec.Node.Relay, sec.Node.Egress = false, true, false
		})
		r.served(t, 1)
		if !strings.Contains(r.log.String(), "ingress=off relay=on egress=off") {
			t.Fatalf("log:\n%s", r.log)
		}
	})
}

// A worker passes its resolver a later config's upstreams only when they
// changed: not the first config's again, and a list once.
func TestUpstreamChangesPassOnlyChangedLists(t *testing.T) {
	a := netip.MustParseAddrPort("198.51.100.53:53")
	b := netip.MustParseAddrPort("203.0.113.53:53")
	u := newUpstreamChanges([]netip.AddrPort{a, b})
	passed := func() ([]netip.AddrPort, bool) {
		select {
		case ups := <-u.changed:
			return ups, true
		default:
			return nil, false
		}
	}
	u.offer(WorkerConfig{DNSUpstreams: []netip.AddrPort{a, b}})
	if ups, ok := passed(); ok {
		t.Errorf("the first config's list again was passed: %v", ups)
	}
	u.offer(WorkerConfig{DNSUpstreams: []netip.AddrPort{a}})
	if ups, ok := passed(); !ok || !slices.Equal(ups, []netip.AddrPort{a}) {
		t.Errorf("a changed list passed as %v, %v", ups, ok)
	}
	u.offer(WorkerConfig{DNSUpstreams: []netip.AddrPort{a}})
	if ups, ok := passed(); ok {
		t.Errorf("the same list again was passed: %v", ups)
	}
	// Latest wins: two changes before the resolver takes one leave the
	// later.
	u.offer(WorkerConfig{DNSUpstreams: []netip.AddrPort{b}})
	u.offer(WorkerConfig{DNSUpstreams: nil})
	if ups, ok := passed(); !ok || ups != nil {
		t.Errorf("after two changes, passed %v, %v; want the later, none", ups, ok)
	}
}

// A server whose map lists no listener serves once its serve has ended,
// and reads connecting once out of its space.
func TestServerWithoutListenersServesUntilRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		none := func(sec *netmap.Section) { sec.Node.Listeners = nil }
		r := runServerSpacesIn(t, s, &fakeSupervisor{}, func(ss *serverSpaces) { ss.report.isolation = supervisor.IsolationContainer }, none)
		r.statusReads(t, "no listener listed", Status{Connection: ConnectionServing, MapVersion: 1}, HealthOK)
		r.maps <- s.buildWithout(t, 2, s.a)
		r.statusReads(t, "out of its space", Status{Connection: ConnectionRemoved, MapVersion: 2, Removed: true}, HealthDown, ProblemRemoved)
	})
}
