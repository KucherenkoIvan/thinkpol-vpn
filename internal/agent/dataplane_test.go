package agent

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/tuntest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/logring"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// A collected WireGuard peer's finalizer uses its bubble's channels, which
// panics outside of it: nothing is collected here (600 MB a run, so mind
// -count).
func TestMain(m *testing.M) {
	if servedAsPlugin() {
		return
	}
	debug.SetGCPercent(-1)
	os.Exit(m.Run())
}

// fastPaths are path timings several times faster than the defaults. A
// suspect link waits a second for an answer: a busy machine can hold a
// probe up for hundreds of milliseconds, and a link closed for that drops
// what is sent meanwhile, a WireGuard handshake included, which is only
// retried after WireGuard's 5 s.
var fastPaths = path.Options{
	Burst:       path.Range{Min: 100 * time.Millisecond, Max: 300 * time.Millisecond},
	Response:    path.Range{Min: 100 * time.Millisecond, Max: 200 * time.Millisecond},
	Idle:        path.Range{Min: 500 * time.Millisecond, Max: time.Second},
	ControlHold: 400 * time.Millisecond,
	DialTimeout: time.Second,
	RedialMin:   10 * time.Millisecond,
	RedialMax:   100 * time.Millisecond,
}

const testRetry = 300 * time.Millisecond

// runningNode is RunDataPlane on virtual TUNs (a fresh one each time the
// data plane starts), with a stack that answers pings and collects
// replies.
type runningNode struct {
	ch      atomic.Pointer[tuntest.ChannelTUN]
	tuns    atomic.Int32
	replies chan packettest.Packet
	maps    chan []byte
	log     *logring.Ring
	ctx     context.Context
	stop    context.CancelFunc
	done    chan error
	// ifc, if set, is the configurator each TUN gets.
	ifc netcfg.Configurator
	// conn is the data plane's connection, read once it returned.
	conn *domain.Connection
	// report and events are the data plane's status and events; status
	// reads the status (the node's, for a node's data plane).
	report report
	events *heardEvents
	status func() Status
}

func newRunningNode() *runningNode {
	n := &runningNode{replies: make(chan packettest.Packet, 64), maps: make(chan []byte, 1), log: logring.New(1 << 20), done: make(chan error, 1),
		events: &heardEvents{}}
	n.ctx, n.stop = context.WithCancel(context.Background())
	n.status = n.report.status
	return n
}

// virtualTUN is the Host's NewTUN on virtual TUNs: a fresh one each
// start, the stack answering pings and collecting replies. Receiving
// from fail makes the start fail.
func (n *runningNode) virtualTUN(fail <-chan struct{}) func(string, int) (wgtun.Device, error) {
	return func(string, int) (wgtun.Device, error) {
		select {
		case <-fail:
			return nil, errors.New("no TUN today")
		default:
		}
		ch := tuntest.NewChannelTUN()
		n.ch.Store(ch)
		n.tuns.Add(1)
		go n.stack(ch)
		return ch.TUN(), nil
	}
}

func (n *runningNode) dataPlane(t *testing.T, reg *transport.Registry, keys NodeKeys, m *netmap.Map) DataPlane {
	h := testHost()
	h.NewConfigurator = func(netcfg.Owner) (netcfg.Configurator, error) { return n.ifc, nil }
	h.NewTUN = n.virtualTUN(nil)
	h.Transports = func(TransportOptions) (*transport.Registry, error) { return reg, nil }
	n.conn = domain.NewConnection(true, false)
	dp := DataPlane{
		Keys: keys, Maps: n.maps, Registry: reg, Inbound: DirectInbound(reg),
		Log:       slog.New(slog.NewTextHandler(n.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Namespace: h.WorkerHost,
		Device:    &h.DeviceHost,
		tuning:    tuning{path: fastPaths, retryAfter: testRetry},
		conn:      n.conn,
		report:    &n.report,
		events:    n.events.add,
	}
	if m == nil {
		return dp
	}
	if sec, err := openSection(m, keys); err == nil && !sec.Node.LANOrTunnel() {
		// Such a section runs as in a worker, without the machine's host parts.
		dp.Device = nil
	}
	dp.member = member(t, m, keys, dp.Device == nil, everything)
	return dp
}

// noRefusals fails t if the data plane's connection refused a move; call
// it once RunDataPlane returned.
func (n *runningNode) noRefusals(t *testing.T) {
	t.Helper()
	if n.conn.Refused() != 0 {
		t.Errorf("the connection refused %d moves", n.conn.Refused())
	}
}

func startNode(t *testing.T, reg *transport.Registry, keys NodeKeys, m *netmap.Map) *runningNode {
	t.Helper()
	n := newRunningNode()
	n.run(t, n.dataPlane(t, reg, keys, m))
	return n
}

func (n *runningNode) run(t *testing.T, dp DataPlane) {
	go func() { n.done <- RunDataPlane(n.ctx, dp) }()
	t.Cleanup(func() {
		n.stop()
		select {
		case <-n.done:
			n.noRefusals(t)
		case <-time.After(10 * time.Second):
			t.Error("the data plane didn't stop")
		}
		if t.Failed() {
			t.Logf("log:\n%s", n.log)
		}
	})
}

func (n *runningNode) stack(ch *tuntest.ChannelTUN) {
	for {
		select {
		case <-n.ctx.Done():
			return
		case b := <-ch.Inbound:
			if reply, ok := packettest.Reply(b); ok {
				select {
				case ch.Outbound <- reply:
				case <-n.ctx.Done():
					return
				}
				continue
			}
			if p, ok := packettest.Parse(b); ok {
				select {
				case n.replies <- p:
				default:
				}
			}
		}
	}
}

// answered reports whether a ping from src to dst is answered within
// timeout.
func (n *runningNode) answered(src, dst netip.Addr, timeout time.Duration) bool {
	deadline := time.After(timeout)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for seq := uint16(1); ; seq++ {
		var out chan []byte // nil until the data plane made a TUN
		if ch := n.ch.Load(); ch != nil {
			out = ch.Outbound
		}
		select {
		case out <- packettest.Echo(src, dst, 7, seq, []byte("ping")):
		case <-tick.C:
			continue
		case <-deadline:
			return false
		}
		for wait := true; wait; {
			select {
			case p := <-n.replies:
				if p.Src == dst && packettest.IsEchoReply(p, 7, seq) {
					return true
				}
			case <-tick.C:
				wait = false
			case <-deadline:
				return false
			}
		}
	}
}

func (n *runningNode) ping(t *testing.T, src, dst netip.Addr) {
	t.Helper()
	if !n.answered(src, dst, 10*time.Second) {
		t.Fatalf("no reply from %v", dst)
	}
}

// applied waits until the status says the data plane runs map version,
// applied: nothing to retry, the last Apply good.
func (n *runningNode) applied(t *testing.T, version uint64) {
	t.Helper()
	soon(t, func() bool {
		st := n.status()
		return st.MapVersion == version && st.DataPlane != nil && !st.Retrying && st.DataPlane.LastApplyError == ""
	})
}

// refused waits until the status counts count maps refused.
func (n *runningNode) refused(t *testing.T, count uint64) {
	t.Helper()
	soon(t, func() bool { return n.status().MapsRefused == count })
}

// logMatches reports whether log has a line matching pattern.
func logMatches(log, pattern string) bool {
	return regexp.MustCompile(pattern).MatchString(log)
}

func memoryRegistry(t *testing.T) (*memory.Network, *transport.Registry) {
	t.Helper()
	net := memory.NewNetwork(memory.Datagram)
	reg, err := transport.NewRegistry(net)
	if err != nil {
		t.Fatal(err)
	}
	return net, reg
}

func TestDataPlaneRunsAndFollowsTheMap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		net, reg := memoryRegistry(t)
		a := startNode(t, reg, s.a, s.verified(t, 1))
		b := startNode(t, reg, s.b, s.verified(t, 1))
		a4, a6 := overlay(1)
		b4, b6 := overlay(2)
		b.ping(t, b4, a4)
		b.ping(t, b6, a6)
		a.ping(t, a4, b4)

		// Version 2 moves a's listener: a closes the old one and opens the new
		// one, b dials the new address.
		old := s.listen
		s.listen = netip.MustParseAddrPort("192.0.2.1:4600")
		v2 := s.build(t, 2)
		a.maps <- v2
		b.maps <- v2
		a.applied(t, 2)
		soon(t, func() bool { return canListen(net, old) })
		b.ping(t, b4, a4)
		if canListen(net, s.listen) {
			t.Fatal("a doesn't listen on its new address")
		}

		// Older and tampered maps leave the node on version 2; only the
		// tampered one counts as refused, and the maps are taken in order.
		a.maps <- s.build(t, 1)
		bad := s.build(t, 3)
		bad[len(bad)-1] ^= 1
		a.maps <- bad
		a.refused(t, 1)
		if v := a.status().MapVersion; v != 2 {
			t.Fatalf("on version %d after an older and a tampered map", v)
		}
		a.ping(t, a4, b4)

		// A closed Maps channel only means no more maps.
		close(a.maps)
		a.ping(t, a4, b4)

		// Stopping undoes it all: the listener goes.
		a.stop()
		if err := <-a.done; err != nil {
			t.Fatal(err)
		}
		a.done <- nil // for the cleanup
		if !canListen(net, s.listen) {
			t.Fatal("a's listener outlived the data plane")
		}
	})
}

// Two nodes of which one has a map with the link's secret replaced connect with
// the old one, whichever end has it, until the old one ends: then the node with
// the new map drops it by itself.
func TestANodeOnTheMapBeforeConnectsUntilItsSecretEnds(t *testing.T) {
	for _, name := range []string{"the listener has the new map", "the dialer has the new map"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestSpace(t)
				_, reg := memoryRegistry(t)
				until := time.Now().Add(time.Hour)
				fresh := []byte("the link's next secret")
				before := s.verified(t, 1)
				env := s.buildBoth(t, 2, func(a, b *netmap.Section) {
					previous := &netmap.PreviousCredential{Credential: s.secret, Until: until}
					a.Inbound[0].Credential, a.Inbound[0].Previous = fresh, previous
					b.Links[0].Endpoints[0].Credential, b.Links[0].Endpoints[0].Previous = fresh, previous
				})
				after, err := netmap.Verify(env, s.trust())
				if err != nil {
					t.Fatal(err)
				}
				maps := [2]*netmap.Map{after, before}
				if name == "the dialer has the new map" {
					maps = [2]*netmap.Map{before, after}
				}
				a := startNode(t, reg, s.a, maps[0])
				b := startNode(t, reg, s.b, maps[1])
				a4, _ := overlay(1)
				b4, _ := overlay(2)
				b.ping(t, b4, a4)
				bubble.Pass(time.Hour - 2*time.Minute)
				a.ping(t, a4, b4)
				bubble.Pass(2*time.Minute + 2*killSwitchReapply)
				if b.answered(b4, a4, 10*time.Second) {
					t.Error("still connected past the old secret's end")
				}
				a.maps <- env
				b.maps <- env
				a.applied(t, 2)
				b.applied(t, 2)
				bubble.Pass(time.Minute)
				b.ping(t, b4, a4)
			})
		})
	}
}

// The same map given again (a SIGHUP, a touched file) is no refusal: the
// count says only what was invalid or not the node's.
func TestARepeatedMapIsNotARefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		a := startNode(t, reg, s.a, s.verified(t, 1))
		a.applied(t, 1)
		a.maps <- s.build(t, 1)
		bad := s.build(t, 2)
		bad[len(bad)-1] ^= 1
		a.maps <- bad
		// Taken in order: version 2 is applied once both went before it.
		a.maps <- s.build(t, 2)
		a.applied(t, 2)
		if n := a.status().MapsRefused; n != 1 {
			t.Errorf("%d maps refused, want the tampered one alone", n)
		}
	})
}

// A node removed from its space stops its data plane and stays idle; a
// later map that has it again brings it back.
func TestDataPlaneStopsWhileRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		net, reg := memoryRegistry(t)
		a := startNode(t, reg, s.a, s.verified(t, 1))
		b := startNode(t, reg, s.b, s.verified(t, 1))
		a4, _ := overlay(1)
		b4, _ := overlay(2)
		b.ping(t, b4, a4)

		without := s.buildWithout(t, 2, s.a)
		a.maps <- without
		b.maps <- without
		a.events.are(t, Event{EventConnected, 1}, Event{EventRemovedFromSpace, 2})
		if st := a.status(); !st.Removed || st.DataPlane != nil {
			t.Fatalf("removed: %+v", st)
		}
		soon(t, func() bool { return canListen(net, s.listen) })
		b.applied(t, 2)
		// Taken, so an older map with the node doesn't bring it back (the
		// next map is taken once the older one was).
		a.maps <- s.build(t, 1)
		// Removed once, said once.
		a.maps <- s.buildWithout(t, 3, s.a)
		soon(t, func() bool { return a.status().MapVersion == 3 })
		if a.tuns.Load() != 1 {
			t.Fatal("a restarted on an older map")
		}
		if c := strings.Count(a.log.String(), "removed from space"); c != 1 {
			t.Fatalf("%d removal messages", c)
		}

		v4 := s.build(t, 4)
		a.maps <- v4
		b.maps <- v4
		a.events.are(t, Event{EventConnected, 1}, Event{EventRemovedFromSpace, 2}, Event{EventBackInSpace, 4}, Event{EventConnected, 4})
		a.applied(t, 4)
		b.ping(t, b4, a4)
		if a.tuns.Load() != 2 {
			t.Fatalf("%d TUNs, want the data plane started twice", a.tuns.Load())
		}
	})
}

// failingConfigurator fails Apply while failing is set. With blocked set,
// an Apply tells it and then waits for ctx's end.
type failingConfigurator struct {
	failing atomic.Bool
	blocked chan struct{}
	closes  atomic.Int32
}

func (c *failingConfigurator) Apply(ctx context.Context, _ netcfg.Config) error {
	if c.blocked != nil {
		c.blocked <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	if c.failing.Load() {
		return errors.New("the kernel said no")
	}
	return nil
}

func (c *failingConfigurator) DefaultRoute(context.Context, netcfg.Family) (netcfg.Route, error) {
	return netcfg.Route{}, netcfg.ErrNoDefaultRoute
}

func (c *failingConfigurator) Survey(context.Context) (netcfg.Survey, error) {
	return netcfg.Survey{}, errors.ErrUnsupported
}

func (c *failingConfigurator) Watch(context.Context) (<-chan struct{}, error) {
	return nil, errors.ErrUnsupported
}

func (c *failingConfigurator) Close() error { c.closes.Add(1); return nil }

func TestAFailedApplyIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		ifc := &failingConfigurator{}
		n := newRunningNode()
		n.ifc = ifc
		n.run(t, n.dataPlane(t, reg, s.a, s.verified(t, 1)))
		n.applied(t, 1)

		ifc.failing.Store(true)
		n.maps <- s.build(t, 2)
		soon(t, func() bool { st := n.status(); return st.MapVersion == 2 && st.Retrying })
		ifc.failing.Store(false)
		// Retried on the data plane's own retryAfter, not the default.
		bubble.Pass(testRetry)
		if st := n.status(); st.Retrying || st.DataPlane.LastApplyError != "" {
			t.Fatalf("after retryAfter: %+v", st)
		}
	})
}

func TestAShutdownDuringTheFirstApplyIsNoFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		ifc := &failingConfigurator{blocked: make(chan struct{})}
		n := newRunningNode()
		n.ifc = ifc
		go func() { n.done <- RunDataPlane(n.ctx, n.dataPlane(t, reg, s.a, s.verified(t, 1))) }()
		<-ifc.blocked
		n.stop()
		if err := <-n.done; err != nil {
			t.Fatalf("got %v", err)
		}
		// Its connection is down with it.
		n.noRefusals(t)
		if n.conn.State() != ConnectionStopped {
			t.Errorf("connection %s after a shutdown during the first start", n.conn.State())
		}
	})
}

// flakyInbound is a's memory listener, opened through Open so the test
// can kill it under the data plane.
type flakyInbound struct {
	net    *memory.Network
	at     string
	mu     sync.Mutex
	opened []time.Time
	last   transport.Listener
}

func (f *flakyInbound) Listeners(netmap.Section) []Listener {
	return []Listener{{Key: "flaky", Transport: memory.Name, Open: func(ctx context.Context, peers transport.Peers) (transport.Listener, error) {
		l, err := f.net.Listen(ctx, transport.ListenConfig{Address: f.at}, transport.Admission{Peers: peers})
		if err == nil {
			f.mu.Lock()
			f.opened = append(f.opened, time.Now())
			f.last = l
			f.mu.Unlock()
		}
		return l, err
	}}}
}

func (*flakyInbound) Changed() <-chan struct{} { return nil }

func (f *flakyInbound) opens() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.opened...)
}

// A listener whose Serve ends on its own is opened again after
// RetryAfter, not before, and not lost.
func TestAStoppedListenerIsReopenedAfterRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		net, reg := memoryRegistry(t)
		in := &flakyInbound{net: net, at: s.listen.String()}
		a := newRunningNode()
		dp := a.dataPlane(t, reg, s.a, s.verified(t, 1))
		dp.Inbound = in
		a.run(t, dp)
		b := startNode(t, reg, s.b, s.verified(t, 1))
		a4, _ := overlay(1)
		b4, _ := overlay(2)
		b.ping(t, b4, a4)

		in.mu.Lock()
		killed := time.Now()
		_ = in.last.Close()
		in.mu.Unlock()
		soon(t, func() bool { return len(in.opens()) == 2 })
		if gap := in.opens()[1].Sub(killed); gap < testRetry {
			t.Fatalf("reopened %v after it stopped, before RetryAfter (%v)", gap, testRetry)
		}
		b.ping(t, b4, a4)
		bubble.Pass(3 * testRetry)
		if n := len(in.opens()); n != 2 {
			t.Fatalf("opened %d times", n)
		}
	})
}

func TestDataPlaneRefusesAMapWithoutTheNode(t *testing.T) {
	s := newTestSpace(t)
	_, reg := memoryRegistry(t)
	stranger := NodeKeys{ID: netmap.NodeID{9}, Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	created := false
	h := testHost()
	h.NewTUN = func(string, int) (wgtun.Device, error) {
		created = true
		return tuntest.NewChannelTUN().TUN(), nil
	}
	err := RunDataPlane(context.Background(), DataPlane{
		Keys: stranger, member: member(t, s.verified(t, 1), stranger, false, everything), conn: domain.NewConnection(true, false), Registry: reg, Inbound: DirectInbound(reg), Namespace: h.WorkerHost, Device: &h.DeviceHost,
	})
	if err == nil {
		t.Fatalf("got %v", err)
	}
	if created {
		t.Fatal("a TUN was created for a map the node isn't in")
	}
}

// A data plane without its connection doesn't run on a made-up one.
func TestDataPlaneNeedsItsConnection(t *testing.T) {
	s := newTestSpace(t)
	_, reg := memoryRegistry(t)
	n := newRunningNode()
	dp := n.dataPlane(t, reg, s.a, s.verified(t, 1))
	dp.conn = nil
	if err := RunDataPlane(n.ctx, dp); err == nil || !strings.Contains(err.Error(), "needs its connection") {
		t.Fatalf("got %v", err)
	}
	if n.tuns.Load() != 0 {
		t.Fatal("a TUN without a connection")
	}
}

// within is whether cond holds once the node has done what it can at once, or
// else a second later: a retry, a blob round and WireGuard's first handshake
// come within it.
func within(cond func() bool) bool {
	synctest.Wait()
	if cond() {
		return true
	}
	bubble.Pass(time.Second)
	return cond()
}

func soon(t *testing.T, cond func() bool) {
	t.Helper()
	if !within(cond) {
		t.Fatal("condition not met in time")
	}
}

func canListen(net *memory.Network, at netip.AddrPort) bool {
	l, err := net.Listen(context.Background(), transport.ListenConfig{Address: at.String()}, transport.Admission{Peers: transport.NewPeerTable()})
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}

// A start that fails before the route table is taken over (no TUN, no
// route table) removes what a crashed run left, which would otherwise
// keep traffic blocked while the node retries.
func TestAFailedStartClearsACrashedRunsRouteTable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		n := newRunningNode()
		dp := n.dataPlane(t, reg, s.b, s.verified(t, 1))
		dp.RouteTable = true
		var cleared atomic.Int32
		dp.Device.ClearConfig = func(netcfg.Owner) error { cleared.Add(1); return nil }
		dp.Namespace.NewTUN = func(string, int) (wgtun.Device, error) { return nil, errors.New("no TUN today") }
		dp.Device.NewRouteTable = func(*slog.Logger, routetable.Guard) (RouteEnforcer, error) { panic("not reached") }
		if err := RunDataPlane(n.ctx, dp); err == nil {
			t.Fatal("RunDataPlane started without a TUN")
		}
		n.noRefusals(t)
		if n.conn.State() != ConnectionStopped {
			t.Errorf("connection %s after a failed first start", n.conn.State())
		}
		if cleared.Load() == 0 {
			t.Error("the failed start left a previous run's route table")
		}
	})
}

// closedTUN is a virtual TUN that counts its Closes.
type closedTUN struct {
	wgtun.Device
	closes *atomic.Int32
}

func (c closedTUN) Close() error { c.closes.Add(1); return c.Device.Close() }

// A failed start takes down what it opened, whichever step failed; until
// the route table is the data plane's own, a crashed run's table goes
// too.
func TestAFailedStartUndoesWhatItOpened(t *testing.T) {
	for _, tc := range []struct {
		name string
		step dataplane.Step
		// tableOpens: the route table opens (and must be closed);
		// applyFails: the first Apply fails at the interface;
		// enforceFails: the route table's first Enforce fails (its
		// Close then removes a crashed run's routes and guard: TP-157).
		tableOpens, applyFails, enforceFails bool
		wantClear                            bool
	}{
		{"route table", dataplane.StepRouteTable, false, false, false, true},
		{"first apply", dataplane.StepInterface, true, true, false, false},
		{"first enforce", dataplane.StepRouteTable, true, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestSpace(t)
				_, reg := memoryRegistry(t)
				n := newRunningNode()
				defer n.stop()
				ifc := &failingConfigurator{}
				n.ifc = ifc
				dp := n.dataPlane(t, reg, s.b, s.verified(t, 1))
				dp.RouteTable = true
				var tunCloses, cleared atomic.Int32
				virtual := dp.Namespace.NewTUN
				dp.Namespace.NewTUN = func(name string, mtu int) (wgtun.Device, error) {
					dev, err := virtual(name, mtu)
					return closedTUN{dev, &tunCloses}, err
				}
				dp.Device.ClearConfig = func(netcfg.Owner) error { cleared.Add(1); return nil }
				table := &wantsTable{}
				if tc.enforceFails {
					table.failing = 1
				}
				dp.Device.NewRouteTable = func(*slog.Logger, routetable.Guard) (RouteEnforcer, error) {
					if !tc.tableOpens {
						return nil, errors.New("no route table today")
					}
					return table, nil
				}
				ifc.failing.Store(tc.applyFails)
				var se *StartError
				if err := RunDataPlane(n.ctx, dp); !errors.As(err, &se) || se.Step != tc.step {
					t.Fatalf("got %v, want a StartError at %s", err, tc.step)
				}
				if tunCloses.Load() != 1 || ifc.closes.Load() != 1 {
					t.Errorf("TUN closed %d times, configurator %d times", tunCloses.Load(), ifc.closes.Load())
				}
				if table.mu.Lock(); tc.tableOpens && table.closes != 1 {
					t.Errorf("route table closed %d times", table.closes)
				}
				table.mu.Unlock()
				if got := cleared.Load() > 0; got != tc.wantClear {
					t.Errorf("a crashed run's table cleared: %v", got)
				}
			})
		})
	}
}
