package wg_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/netip"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/tun/tuntest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/wg"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const wait = 10 * time.Second

// The tests here run in synctest bubbles. wireguard-go drains a removed peer's
// queues in a finalizer, which panics on a channel made in a bubble: with no
// garbage collection, none runs.
func TestMain(m *testing.M) {
	debug.SetGCPercent(-1)
	os.Exit(m.Run())
}

var fast = path.Options{
	Burst:       path.Range{Min: 30 * time.Millisecond, Max: 60 * time.Millisecond},
	Response:    path.Range{Min: 20 * time.Millisecond, Max: 40 * time.Millisecond},
	Idle:        path.Range{Min: 100 * time.Millisecond, Max: 200 * time.Millisecond},
	ControlHold: 40 * time.Millisecond,
	DialTimeout: 150 * time.Millisecond,
	RedialMin:   10 * time.Millisecond,
	RedialMax:   100 * time.Millisecond,
}

func id(name string) path.NodeID {
	var id path.NodeID
	copy(id[:], name)
	return id
}

func prefix(s string) netip.Prefix { return netip.MustParsePrefix(s) }
func addr(s string) netip.Addr     { return netip.MustParseAddr(s) }

// pnode is a path node on a memory network, accepting links from the
// nodes it was told about.
type pnode struct {
	*path.Node
	name  string
	peers *transport.PeerTable
	in    []transport.PeerLink
	table path.Table
}

func newNode(t *testing.T, n *memory.Network, name string) *pnode {
	t.Helper()
	return newNodeWith(t, n, name, fast)
}

func newNodeWith(t *testing.T, n *memory.Network, name string, opts path.Options) *pnode {
	t.Helper()
	node, err := path.NewNode(id(name), opts)
	if err != nil {
		t.Fatal(err)
	}
	p := &pnode{Node: node, name: name, peers: transport.NewPeerTable()}
	l, err := n.Listen(context.Background(), transport.ListenConfig{Address: name}, transport.Admission{Peers: p.peers})
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = node.Serve(memory.Name, l)
	}()
	t.Cleanup(func() {
		_ = node.Close()
		_ = l.Close()
		<-served
	})
	return p
}

// dial makes from keep a link to to.
func dial(n *memory.Network, from, to *pnode) {
	secret := []byte(from.name + ">" + to.name)
	to.in = append(to.in, transport.PeerLink{Peer: transport.Identity{Node: id(from.name)}, Verifier: secret})
	to.peers.Set(to.in)
	from.table.Links = append(from.table.Links, path.Link{Node: id(to.name), Endpoints: []path.Endpoint{{
		Transport: memory.Name, Dialer: n, Address: to.name, Config: transport.DialConfig{Credential: secret},
	}}})
	from.Update(from.table)
}

// end is a node's WireGuard device straight on a channel TUN.
type end struct {
	key netmap.WireGuardPrivateKey
	tun *tuntest.ChannelTUN
	dev *wg.Device
}

func newEnd(t *testing.T, n *pnode) *end {
	e := &end{key: netmap.GenerateWireGuardKey(), tun: tuntest.NewChannelTUN()}
	e.dev = wg.New(n.name, e.tun.TUN(), n.NewBind(), nil)
	t.Cleanup(func() { _ = e.dev.Close() })
	return e
}

func configure(t *testing.T, d *wg.Device, key netmap.WireGuardPrivateKey, peers ...wg.Peer) {
	t.Helper()
	if err := d.Configure(key, peers); err != nil {
		t.Fatal(err)
	}
}

func setPeers(t *testing.T, n *pnode, set map[*path.Bind][]path.Peer) {
	t.Helper()
	if err := n.SetPeers(set); err != nil {
		t.Fatal(err)
	}
}

// expect waits for a packet on ch that p accepts.
func expect(t *testing.T, ch <-chan []byte, what string, ok func(packettest.Packet) bool) {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case b := <-ch:
			if p, parsed := packettest.Parse(b); parsed && ok(p) {
				return
			}
		case <-deadline:
			t.Fatalf("no %s", what)
		}
	}
}

// pings sends out an echo every 50 ms, as WireGuard's handshake doesn't keep
// every packet that waits for it, until stop.
func pings(out chan<- []byte, src, dst netip.Addr) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for seq := uint16(1); ; seq++ {
			select {
			case out <- packettest.Echo(src, dst, 1, seq, nil):
			case <-ctx.Done():
				return
			}
			select {
			case <-time.After(50 * time.Millisecond):
			case <-ctx.Done():
				return
			}
		}
	}()
	return cancel
}

// One node, one router, two WireGuard devices: the overlay device with a
// device peer, and an egress device whose exit claims the default routes.
// Both claim overlapping allowed IPs in their own device, which one
// device couldn't hold; the router picks the device.
func TestTwoDevicesBehindOneRouter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, b, x := newNode(t, net, "A"), newNode(t, net, "B"), newNode(t, net, "X")
		dial(net, a, b)
		dial(net, a, x)

		aTUN := tuntest.NewChannelTUN()
		r := router.New(aTUN.TUN())
		t.Cleanup(func() { _ = r.Close() })
		overlayEgress, err := r.NewEgress("overlay", 1400)
		if err != nil {
			t.Fatal(err)
		}
		exitEgress, err := r.NewEgress("exit", 1400)
		if err != nil {
			t.Fatal(err)
		}
		aKey := netmap.GenerateWireGuardKey()
		overlay := wg.New("overlay", overlayEgress, a.NewBind(), nil)
		exit := wg.New("exit", exitEgress, a.NewBind(), nil)
		t.Cleanup(func() { _ = overlay.Close() })
		t.Cleanup(func() { _ = exit.Close() })
		// A peer key lives in one device: all of A's Binds are set at once.
		setPeers(t, a, map[*path.Bind][]path.Peer{
			overlay.Bind(): {{ID: id("B"), FirstHops: []path.NodeID{id("B")}}},
			exit.Bind():    {{ID: id("X"), FirstHops: []path.NodeID{id("X")}}},
		})
		bEnd, xEnd := newEnd(t, b), newEnd(t, x)
		setPeers(t, b, map[*path.Bind][]path.Peer{bEnd.dev.Bind(): {{ID: id("A"), FirstHops: []path.NodeID{id("A")}}}})
		setPeers(t, x, map[*path.Bind][]path.Peer{xEnd.dev.Bind(): {{ID: id("A"), FirstHops: []path.NodeID{id("A")}}}})

		aV4, aV6 := addr("100.64.0.1"), addr("fd00:1::1")
		aIPs := []netip.Prefix{prefix("100.64.0.1/32"), prefix("fd00:1::1/128")}
		configure(t, overlay, aKey, wg.Peer{Key: bEnd.key.Public(), Node: id("B"), AllowedIPs: []netip.Prefix{prefix("100.64.0.2/32"), prefix("fd00:1::2/128")}})
		configure(t, exit, aKey, wg.Peer{Key: xEnd.key.Public(), Node: id("X"), AllowedIPs: []netip.Prefix{prefix("0.0.0.0/0"), prefix("::/0")}})
		configure(t, bEnd.dev, bEnd.key, wg.Peer{Key: aKey.Public(), Node: id("A"), AllowedIPs: aIPs})
		configure(t, xEnd.dev, xEnd.key, wg.Peer{Key: aKey.Public(), Node: id("A"), AllowedIPs: aIPs})
		err = r.SetTable(router.Table{
			Overlay: []netip.Prefix{prefix("100.64.0.0/16"), prefix("fd00:1::/48")},
			Peers: []router.Route{
				{Prefix: prefix("100.64.0.2/32"), Egress: overlayEgress},
				{Prefix: prefix("fd00:1::2/128"), Egress: overlayEgress},
			},
			Rules: []router.Route{{Prefix: prefix("0.0.0.0/0"), Egress: exitEgress}, {Prefix: prefix("::/0"), Egress: exitEgress}},
			Local: []netip.Addr{aV4, aV6},
		})
		if err != nil {
			t.Fatal(err)
		}

		for _, c := range []struct {
			src, dst netip.Addr
			at       *end
		}{
			{aV4, addr("100.64.0.2"), bEnd},
			{aV6, addr("fd00:1::2"), bEnd},
			{aV4, addr("192.0.2.80"), xEnd},
			{aV6, addr("2001:db8::80"), xEnd},
		} {
			// Retry: the first packets wait for WireGuard's handshake.
			stop := pings(aTUN.Outbound, c.src, c.dst)
			expect(t, c.at.tun.Inbound, "ping to "+c.dst.String(), func(p packettest.Packet) bool { return p.Dst == c.dst && p.Src == c.src })
			stop()
			reply := packettest.UDPDatagram(netip.AddrPortFrom(c.dst, 53), netip.AddrPortFrom(c.src, 5353), []byte("back"))
			c.at.tun.Outbound <- reply
			expect(t, aTUN.Inbound, "reply from "+c.dst.String(), func(p packettest.Packet) bool {
				_, _, data, ok := packettest.UDPData(p)
				return ok && p.Src == c.dst && p.Dst == c.src && bytes.Equal(data, []byte("back"))
			})
		}

		// A peer that lets itself send A anything can't use A as a router: B,
		// from its own overlay address, to a LAN address behind A.
		configure(t, bEnd.dev, bEnd.key, wg.Peer{Key: aKey.Public(), Node: id("A"), AllowedIPs: []netip.Prefix{prefix("0.0.0.0/0")}})
		before := r.Counters().NotLocal
		bEnd.tun.Outbound <- packettest.UDPDatagram(netip.MustParseAddrPort("100.64.0.2:4000"), netip.MustParseAddrPort("192.168.1.5:53"), []byte("in"))
		bubble.Pass(time.Second)
		if r.Counters().NotLocal == before {
			t.Fatalf("router %+v: the packet for 192.168.1.5 wasn't dropped as not local", r.Counters())
		}
		select {
		case b := <-aTUN.Inbound:
			t.Fatalf("A's TUN got %x", b)
		default:
		}
	})
}

// A peer without a path fails every send; that is counted, not logged as
// an error over and over.
func TestPathlessPeersDoNotFloodTheLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a := newNode(t, net, "A")
		var log recorder
		ch := tuntest.NewChannelTUN()
		key := netmap.GenerateWireGuardKey()
		dev := wg.New("overlay", ch.TUN(), a.NewBind(), slog.New(&log))
		t.Cleanup(func() { _ = dev.Close() })
		setPeers(t, a, map[*path.Bind][]path.Peer{dev.Bind(): {{ID: id("Z")}}})
		configure(t, dev, key, wg.Peer{Key: netmap.GenerateWireGuardKey().Public(), Node: id("Z"), AllowedIPs: []netip.Prefix{prefix("100.64.0.9/32")}})
		for range 3 {
			ch.Outbound <- packettest.Echo(addr("100.64.0.1"), addr("100.64.0.9"), 1, 1, nil)
		}
		bubble.Pass(time.Second)
		if a.Counters().NoPath == 0 {
			t.Fatal("nothing tried the pathless peer")
		}
		if errs := log.errors(); len(errs) != 0 {
			t.Fatalf("logged as errors: %q", errs)
		}
	})
}

// pendingExit is A's exit device with one peer, X, whose handshakes
// A's steady traffic keeps WireGuard initiating.
type pendingExit struct {
	dev  *wg.Device
	aKey netmap.WireGuardPrivateKey
	x    *end
}

// newPendingExit starts A's traffic to X; X's device has no peers, so it
// doesn't answer until it is configured with A's key. A's peer X is
// reached through node via.
func newPendingExit(t *testing.T, via string) *pendingExit {
	net := memory.NewNetwork(memory.Datagram)
	a, x := newNode(t, net, "A"), newNode(t, net, "X")
	dial(net, a, x)
	ch := tuntest.NewChannelTUN()
	e := &pendingExit{dev: wg.New("exit", ch.TUN(), a.NewBind(), nil), aKey: netmap.GenerateWireGuardKey(), x: newEnd(t, x)}
	t.Cleanup(func() { _ = e.dev.Close() })
	setPeers(t, a, map[*path.Bind][]path.Peer{e.dev.Bind(): {{ID: id("X"), FirstHops: []path.NodeID{id("X")}}}})
	setPeers(t, x, map[*path.Bind][]path.Peer{e.x.dev.Bind(): {{ID: id("A"), FirstHops: []path.NodeID{id("A")}}}})
	e.configure(t, via)
	configure(t, e.x.dev, e.x.key)
	if p := e.peer(t); !p.HandshakePendingSince.IsZero() {
		t.Fatalf("pending before anything was sent: %+v", p)
	}
	t.Cleanup(pings(ch.Outbound, addr("100.64.0.1"), addr("192.0.2.80")))
	return e
}

// configure gives A's device its peer X, reached through node via.
func (e *pendingExit) configure(t *testing.T, via string) {
	t.Helper()
	configure(t, e.dev, e.aKey, wg.Peer{Key: e.x.key.Public(), Node: id(via), AllowedIPs: []netip.Prefix{prefix("0.0.0.0/0")}})
}

// answer has X take A in, so it answers A's initiations.
func (e *pendingExit) answer(t *testing.T) {
	t.Helper()
	configure(t, e.x.dev, e.x.key, wg.Peer{Key: e.aKey.Public(), Node: id("A"), AllowedIPs: []netip.Prefix{prefix("100.64.0.1/32")}})
}

func (e *pendingExit) peer(t *testing.T) wg.PeerStatus {
	t.Helper()
	peers, err := e.dev.Peers()
	if err != nil || len(peers) != 1 {
		t.Fatalf("peers %+v, %v", peers, err)
	}
	return peers[0]
}

// initiatedAgain is when an unanswered initiation has been followed by another.
const initiatedAgain = wg.RekeyTimeout + time.Second

func pending(p wg.PeerStatus) bool { return !p.HandshakePendingSince.IsZero() }

// A peer whose WireGuard doesn't answer (it doesn't know A's key) has a
// handshake pending since A's first initiation, under steady traffic and
// without a log. WireGuard removing the peer and adding it back with the
// same key (its Node changed) starts afresh; the first completed
// handshake clears it.
func TestAnUnansweredHandshakeStaysPendingUntilOneCompletes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newPendingExit(t, "X")
		bubble.Pass(time.Second)
		first := e.peer(t).HandshakePendingSince
		if first.IsZero() {
			t.Fatal("never pending")
		}
		bubble.Pass(initiatedAgain) // the first one stays
		if p := e.peer(t); p.HandshakePendingSince != first || !p.LastHandshake.IsZero() {
			t.Fatalf("pending since %v, then %+v", first, p)
		}

		// Y has no path: A's initiations to it go nowhere.
		moved := time.Now()
		e.configure(t, "Y")
		bubble.Pass(time.Second)
		if p := e.peer(t); !pending(p) || p.HandshakePendingSince.Before(moved) {
			t.Fatalf("re-added through Y at %v, pending since %v", moved, p.HandshakePendingSince)
		}
		e.configure(t, "X")

		e.answer(t)
		bubble.Pass(initiatedAgain)
		if p := e.peer(t); pending(p) || p.LastHandshake.IsZero() {
			t.Fatalf("still pending after a handshake: %+v", p)
		}
	})
}

// A handshake X initiates answers A's pending one too: A's own
// initiations go to Y, which has no path, so only X's can complete.
func TestAPeersInitiationClearsAPendingOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newPendingExit(t, "Y")
		bubble.Pass(time.Second)
		if p := e.peer(t); !pending(p) {
			t.Fatalf("never pending: %+v", p)
		}
		e.answer(t)
		t.Cleanup(pings(e.x.tun.Outbound, addr("192.0.2.80"), addr("100.64.0.1")))
		bubble.Pass(initiatedAgain)
		if p := e.peer(t); pending(p) {
			t.Fatalf("A answered X's initiation, still pending: %+v", p)
		}
	})
}

// The far end lost its session while the link was suspended, or while the machine slept
// with it open: WireGuard would find that out after 15 s. A packet sent then arrives at once.
func TestASessionEndsWithItsLinks(t *testing.T) {
	for name, slept := range map[string]time.Duration{"suspended": 0, "slept": time.Hour} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				net := memory.NewNetwork(memory.Stream)
				var asleep atomic.Int64
				opts := fast
				opts.WallClock = func() time.Time { return time.Now().Add(time.Duration(asleep.Load())) }
				a, x := newNodeWith(t, net, "A", opts), newNode(t, net, "X")
				dial(net, a, x)
				a.table.Links[0].Suspends = true
				a.Update(a.table)
				aEnd, xEnd := newEnd(t, a), newEnd(t, x)
				setPeers(t, a, map[*path.Bind][]path.Peer{aEnd.dev.Bind(): {{ID: id("X"), FirstHops: []path.NodeID{id("X")}}}})
				setPeers(t, x, map[*path.Bind][]path.Peer{xEnd.dev.Bind(): {{ID: id("A"), FirstHops: []path.NodeID{id("A")}}}})
				src, dst := addr("100.64.0.1"), addr("100.64.0.2")
				toX := wg.Peer{Key: xEnd.key.Public(), Node: id("X"), AllowedIPs: []netip.Prefix{netip.PrefixFrom(dst, 32)}}
				toA := wg.Peer{Key: aEnd.key.Public(), Node: id("A"), AllowedIPs: []netip.Prefix{netip.PrefixFrom(src, 32)}}
				configure(t, aEnd.dev, aEnd.key, toX)
				configure(t, xEnd.dev, xEnd.key, toA)
				arrives := func(seq uint16) {
					t.Helper()
					start := time.Now()
					aEnd.tun.Outbound <- packettest.Echo(src, dst, 1, seq, nil)
					expect(t, xEnd.tun.Inbound, "ping", func(p packettest.Packet) bool { return p.Dst == dst })
					if took := time.Since(start); took > time.Second {
						t.Fatalf("ping %d took %v", seq, took)
					}
				}
				arrives(1)
				if slept == 0 {
					<-a.Rest(true)
				}
				configure(t, xEnd.dev, xEnd.key)
				configure(t, xEnd.dev, xEnd.key, toA)
				asleep.Add(int64(slept))
				if slept > 0 { // this one may go with the old session
					aEnd.tun.Outbound <- packettest.Echo(src, dst, 1, 2, nil)
					bubble.Pass(time.Second)
					if peers, err := xEnd.dev.Peers(); err != nil || peers[0].LastHandshake.IsZero() {
						t.Errorf("no new session until the next packet: %+v, %v", peers, err)
					}
				}
				arrives(3)
			})
		})
	}
}

// The name the log's handshake tracking computes for a peer is the one
// WireGuard's own messages carry, so a removed peer is forgotten.
func TestPeerNamesAreWireGuards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a := newNode(t, net, "A")
		var log recorder
		ch := tuntest.NewChannelTUN()
		dev := wg.New("overlay", ch.TUN(), a.NewBind(), slog.New(&log))
		t.Cleanup(func() { _ = dev.Close() })
		peer := netmap.GenerateWireGuardKey().Public()
		configure(t, dev, netmap.GenerateWireGuardKey(), wg.Peer{Key: peer, Node: id("Z"), AllowedIPs: []netip.Prefix{prefix("100.64.0.9/32")}})
		log.mu.Lock()
		defer log.mu.Unlock()
		for _, rec := range log.recs {
			if strings.HasPrefix(rec.Message, wg.PeerName(peer)+" - ") {
				return
			}
		}
		var msgs []string
		for _, rec := range log.recs {
			msgs = append(msgs, rec.Message)
		}
		t.Errorf("no message names %s: %q", wg.PeerName(peer), msgs)
	})
}

type recorder struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (r *recorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, rec)
	return nil
}
func (r *recorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *recorder) WithGroup(string) slog.Handler      { return r }

func (r *recorder) errors() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, rec := range r.recs {
		if rec.Level >= slog.LevelError {
			out = append(out, rec.Message)
		}
	}
	return out
}

func TestConfigureKeepsSessionsAndRefusesBadPeers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, b := newNode(t, net, "A"), newNode(t, net, "B")
		dial(net, a, b)
		aEnd, bEnd := newEnd(t, a), newEnd(t, b)
		setPeers(t, a, map[*path.Bind][]path.Peer{aEnd.dev.Bind(): {{ID: id("B"), FirstHops: []path.NodeID{id("B")}}}})
		setPeers(t, b, map[*path.Bind][]path.Peer{bEnd.dev.Bind(): {{ID: id("A"), FirstHops: []path.NodeID{id("A")}}}})
		toB := wg.Peer{Key: bEnd.key.Public(), Node: id("B"), AllowedIPs: []netip.Prefix{prefix("100.64.0.2/32")}}
		configure(t, aEnd.dev, aEnd.key, toB)
		configure(t, bEnd.dev, bEnd.key, wg.Peer{Key: aEnd.key.Public(), Node: id("A"), AllowedIPs: []netip.Prefix{prefix("100.64.0.1/32")}})

		ping := func() {
			t.Helper()
			defer pings(aEnd.tun.Outbound, addr("100.64.0.1"), addr("100.64.0.2"))()
			expect(t, bEnd.tun.Inbound, "ping", func(packettest.Packet) bool { return true })
		}
		ping()
		handshake := func() time.Time {
			t.Helper()
			peers, err := aEnd.dev.Peers()
			if err != nil || len(peers) != 1 || peers[0].Node != id("B") || peers[0].Key != toB.Key {
				t.Fatalf("peers %+v, %v", peers, err)
			}
			return peers[0].LastHandshake
		}
		first := handshake()
		if first.IsZero() {
			t.Fatal("no handshake after a ping")
		}

		// Same config, then more allowed IPs: the session stays.
		configure(t, aEnd.dev, aEnd.key, toB)
		toB.AllowedIPs = append(toB.AllowedIPs, prefix("fd00:1::2/128"))
		configure(t, aEnd.dev, aEnd.key, toB)
		ping()
		if got := handshake(); !got.Equal(first) {
			t.Fatalf("handshake at %v, was %v: reconfiguring restarted the session", got, first)
		}
		if peers, _ := aEnd.dev.Peers(); peers[0].TxBytes == 0 || peers[0].RxBytes == 0 {
			t.Fatalf("no traffic counted: %+v", peers[0])
		}

		other := netmap.GenerateWireGuardKey().Public()
		for name, peers := range map[string][]wg.Peer{
			"own key":         {{Key: aEnd.key.Public(), Node: id("C"), AllowedIPs: []netip.Prefix{prefix("100.64.0.3/32")}}},
			"zero key":        {{Node: id("C")}},
			"zero node":       {{Key: other}},
			"key twice":       {toB, {Key: toB.Key, Node: id("C")}},
			"node twice":      {toB, {Key: other, Node: id("B")}},
			"overlapping IPs": {toB, {Key: other, Node: id("C"), AllowedIPs: []netip.Prefix{prefix("100.64.0.0/24")}}},
			"invalid IP":      {{Key: other, Node: id("C"), AllowedIPs: []netip.Prefix{{}}}},
		} {
			if err := aEnd.dev.Configure(aEnd.key, peers); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
		if err := aEnd.dev.Configure(netmap.WireGuardPrivateKey{}, nil); err == nil {
			t.Error("zero private key accepted")
		}
		if handshake().IsZero() {
			t.Fatal("a refused config changed the device")
		}

		configure(t, aEnd.dev, aEnd.key)
		if peers, err := aEnd.dev.Peers(); err != nil || len(peers) != 0 {
			t.Fatalf("peers after removing all: %+v, %v", peers, err)
		}
	})
}

// WireGuard never gets a socket: no listen port, no firewall mark.
func TestNoListenPortOrMark(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a := newNode(t, net, "A")
		e := newEnd(t, a)
		configure(t, e.dev, e.key)
		peers, err := e.dev.Peers()
		if err != nil || len(peers) != 0 {
			t.Fatalf("%+v %v", peers, err)
		}
		if s := wg.IpcGetForTest(e.dev); strings.Contains(s, "listen_port=") || strings.Contains(s, "fwmark=") {
			t.Fatalf("device reports a port or a mark:\n%s", s)
		}
	})
}
