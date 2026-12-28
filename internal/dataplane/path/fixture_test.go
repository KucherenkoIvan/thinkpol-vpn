package path_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

// testOptions close a link silent under traffic within deadBusy (S + R + T),
// an idle one within deadIdle (I + T; T is 2 s unshaped).
var testOptions = path.Options{
	Idle:     path.Range{Min: 2 * time.Second, Max: 4 * time.Second},
	HoldDown: holdDown,
}

const (
	deadBusy = 4500 * time.Millisecond
	deadIdle = 6 * time.Second
	holdDown = 10 * time.Second

	step = 100 * time.Millisecond // between two rounds of a test's traffic
)

// wait bounds every wait for something that should happen. Fabric tests run
// in a synctest bubble, whose clock moves only while everything waits.
const wait = time.Minute

// inBubble runs test in a bubble, over a memory network of sem.
func inBubble(t *testing.T, sem memory.Semantics, test func(t *testing.T, f *fabric)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { test(t, newFabric(t, sem)) })
}

// eachSemantics runs a test over a datagram and a stream memory transport.
func eachSemantics(t *testing.T, test func(t *testing.T, f *fabric)) {
	for _, sem := range []memory.Semantics{memory.Datagram, memory.Stream} {
		t.Run(sem.String(), func(t *testing.T) {
			t.Parallel()
			inBubble(t, sem, test)
		})
	}
}

var pass = bubble.Pass

// during calls each after every step of d.
func during(d time.Duration, each func()) {
	for done := time.Duration(0); done < d; done += step {
		pass(step)
		each()
	}
}

// fabric is a set of nodes on one memory network. Links can be silenced:
// their packets vanish in both directions without an error, as on a
// datagram transport whose far end died or a censor started dropping.
type fabric struct {
	t       *testing.T
	tr      *memory.Network
	slow    *memory.Network // for the endpoints of the transport "slow"
	opts    path.Options
	changed chan struct{} // a node's links changed (path.Options.OnLinks)
	log     lockedBuffer  // the nodes', at info level
	ups     atomic.Int32  // how often a node was told of a neighbor (path.Options.OnUp)

	mu       sync.Mutex
	silenced map[string]bool // "from>to" for what from sends, "from<to" for what it receives
	limits   map[string]int  // "from>to": the longest packet from's links to to carry
	nodes    map[string]*fnode
	dialed   map[string][]dialedLink // "from>to", oldest first

	// drop, if set, says which frames vanish on the way from a node to its
	// neighbor. It runs on the links' goroutines.
	drop func(from, to string, frame []byte) bool

	// verdict, if set, is the health of from's n'th link to to (from 0).
	verdict func(from, to string, n int) transport.Report

	// wrap, if set, goes around every new link's end at a node.
	wrap func(at string, l transport.Link) transport.Link
}

func (f *fabric) wrapped(at string, l transport.Link) transport.Link {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wrap == nil {
		return l
	}
	return f.wrap(at, l)
}

type wrappingListener struct {
	transport.Listener
	f  *fabric
	at string
}

func (l wrappingListener) Accept(ctx context.Context) (transport.Link, transport.Identity, error) {
	tl, peer, err := l.Listener.Accept(ctx)
	if err == nil {
		tl = l.f.wrapped(l.at, tl)
	}
	return tl, peer, err
}

type dialedLink struct {
	transport.Link
	at time.Time
}

type fnode struct {
	*path.Node
	name    string
	peers   *transport.PeerTable
	inbound []transport.PeerLink
	table   path.Table
}

func newFabric(t *testing.T, sem memory.Semantics, opts ...memory.Option) *fabric {
	f := &fabric{
		t: t, tr: memory.NewNetwork(sem, opts...), opts: testOptions, changed: make(chan struct{}, 1),
		silenced: map[string]bool{}, limits: map[string]int{}, nodes: map[string]*fnode{},
		dialed: map[string][]dialedLink{},
	}
	f.opts.Log = slog.New(slog.NewTextHandler(&f.log, nil))
	f.opts.OnUp = func() { f.ups.Add(1) }
	f.opts.OnLinks = func() {
		select {
		case f.changed <- struct{}{}:
		default:
		}
	}
	return f
}

// until waits for a change of some node's links that makes cond hold, and
// returns how long that took.
func (f *fabric) until(what string, cond func() bool) time.Duration {
	f.t.Helper()
	start := time.Now()
	limit := time.After(wait)
	for {
		synctest.Wait()
		if cond() {
			return time.Since(start)
		}
		select {
		case <-f.changed:
		case <-limit:
			f.t.Fatalf("not within %v: %s", wait, what)
		}
	}
}

func id(name string) path.NodeID {
	var id path.NodeID
	copy(id[:], name)
	return id
}

func hexID(name string) string {
	i := id(name)
	return hex.EncodeToString(i[:])
}

// add starts nodes, each listening on the memory network under its name.
func (f *fabric) add(names ...string) {
	f.t.Helper()
	for _, name := range names {
		node, err := path.NewNode(id(name), f.opts)
		if err != nil {
			f.t.Fatal(err)
		}
		n := &fnode{Node: node, name: name, peers: transport.NewPeerTable()}
		l, err := f.tr.Listen(context.Background(), transport.ListenConfig{Address: name}, transport.Admission{Peers: n.peers})
		if err != nil {
			f.t.Fatal(err)
		}
		served := make(chan struct{})
		go func() {
			defer close(served)
			_ = n.Serve(memory.Name, wrappingListener{l, f, name})
		}()
		f.t.Cleanup(func() {
			_ = n.Close()
			_ = l.Close()
			<-served
		})
		f.mu.Lock()
		f.nodes[name] = n
		f.mu.Unlock()
	}
}

func (f *fabric) node(name string) *fnode {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.nodes[name]
	if n == nil {
		f.t.Fatalf("no node %s", name)
	}
	return n
}

// accept lets from dial to with a secret, and returns the secret.
func (f *fabric) accept(to, from string, space transport.SpaceID) []byte {
	b := f.node(to)
	secret := []byte("secret " + from + ">" + to)
	b.inbound = append(b.inbound, transport.PeerLink{Peer: transport.Identity{Space: space, Node: id(from)}, Verifier: secret})
	b.peers.Set(b.inbound)
	synctest.Wait() // the listener takes the table on a goroutine of its own
	return secret
}

// dial makes from keep a link to to, and waits until it is up.
func (f *fabric) dial(from, to string) {
	f.t.Helper()
	secret := f.accept(to, from, transport.SpaceID{})
	a := f.node(from)
	a.table.Links = append(a.table.Links, path.Link{Node: id(to), Endpoints: []path.Endpoint{{
		Transport: memory.Name,
		Dialer:    silenceable{f: f, from: from, to: to},
		Address:   to,
		Config:    transport.DialConfig{Credential: secret},
	}}})
	a.Update(a.table)
	f.waitUp(from, to)
}

// route adds a route at a node: packets for dst go through next hops.
func (f *fabric) route(at, dst string, next ...string) {
	n := f.node(at)
	r := path.Route{Destination: id(dst)}
	for _, h := range next {
		r.NextHops = append(r.NextHops, id(h))
	}
	n.table.Routes = append(n.table.Routes, r)
	n.Update(n.table)
}

// silence makes the links from dials to go quiet both ways, or stops it.
func (f *fabric) silence(from, to string, on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.silenced[from+">"+to] = on
	f.silenced[from+"<"+to] = on
}

// silenceInbound loses only what to sends to from, on the links from dials.
func (f *fabric) silenceInbound(from, to string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.silenced[from+"<"+to] = true
}

func (f *fabric) dropped(from, to string, frame []byte) bool {
	f.mu.Lock()
	drop := f.drop
	f.mu.Unlock()
	return drop != nil && drop(from, to, frame)
}

func (f *fabric) setDrop(drop func(from, to string, frame []byte) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drop = drop
}

func (f *fabric) isSilenced(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.silenced[key]
}

func (f *fabric) neighbor(at, of string) (path.NeighborStatus, bool) {
	for _, s := range f.node(at).Neighbors() {
		if s.Node == id(of) {
			return s, true
		}
	}
	return path.NeighborStatus{}, false
}

func (f *fabric) isUp(at, of string) bool {
	s, ok := f.neighbor(at, of)
	return ok && s.State == path.Up
}

func (f *fabric) waitUp(at, of string) {
	f.t.Helper()
	f.until(at+" sees "+of+" up", func() bool { return f.isUp(at, of) })
}

// rawLink dials to as from, outside any node. Like any adjacent node it
// answers to's probes, so to keeps counting the link as up.
func (f *fabric) rawLink(from, to string) transport.Link {
	f.t.Helper()
	secret := f.accept(to, from, transport.SpaceID{})
	l, err := f.tr.Dial(context.Background(), to, transport.DialConfig{Credential: secret})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = l.Close() })
	replies := make(chan []byte, 1)
	go func() {
		buf := make([]byte, transport.MaxPacketSize)
		for {
			n, err := l.ReadPacket(buf)
			if err != nil {
				return
			}
			switch buf[0] {
			case 2:
				_ = l.WritePacket(append([]byte{3}, buf[1:n]...))
			case 3:
				replies <- bytes.Clone(buf[:n])
			}
		}
	}()
	probe := append([]byte{2, 0, 1, 2, 3, 4, 5, 6, 7, 8}, unreadProbe...)
	if err := l.WritePacket(probe); err != nil {
		f.t.Fatal(err)
	}
	if got, want := <-replies, append([]byte{3}, probe[1:10]...); !bytes.HasPrefix(got, want) {
		f.t.Fatalf("probe answered with %x, want %x and a seq and ack", got, want)
	}
	return l
}

// unread is the seq and ack of a frame spoken by hand: 0, as if nothing had been
// read, which no node counts as an answer.
var unread = make([]byte, 8)

// unreadProbe is a probe's or reply's: its map version, 0, too.
var unreadProbe = make([]byte, 16)

// packet is a packet frame spoken by hand.
func packet(hops byte, dst, src string, msg []byte) []byte {
	d, s := id(dst), id(src)
	return slices.Concat([]byte{6, hops}, d[:], s[:], unread, msg)
}

// WireGuard-shaped messages: what the path layer counts as signs of life.
// wgMsg is a WireGuard-shaped data message carrying a tag (≤ 32 bytes).
func wgMsg(tag string) []byte {
	m := make([]byte, 48)
	m[0] = 4
	copy(m[16:], tag)
	return m
}

// wgFullMTUData is a WireGuard-shaped data message as long as a full-MTU
// packet on a TUN of mtu bytes (32 bytes of WireGuard overhead plus mtu).
func wgFullMTUData(mtu int) []byte {
	m := make([]byte, 32+mtu)
	m[0] = 4
	return m
}

func tagOf(m []byte) string {
	if len(m) != 48 {
		return string(m)
	}
	return string(bytes.TrimRight(m[16:], "\x00"))
}

// exchange is one round of traffic that tolerates loss: A sends, B answers
// whatever reached it to the endpoint it came with, as WireGuard does, and
// A takes what came back. It returns the hops each end is on.
func exchange(a, b *rawBind, toB conn.Endpoint, msg []byte) (aHop, bHop string) {
	_ = a.Send([][]byte{msg}, toB)
	if r, ok := b.drain(); ok {
		_ = b.Send([][]byte{wgMsg("answer")}, r.ep)
	}
	a.drain()
	return a.current("B"), b.current("A")
}

// silenceable dials over the fabric's network; the links it opens go quiet
// while the fabric silences them.
type silenceable struct {
	f        *fabric
	from, to string
	tr       *memory.Network // nil: the fabric's
}

func (d silenceable) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	l, err := cmp.Or(d.tr, d.f.tr).Dial(ctx, endpoint, cfg)
	if err != nil {
		return nil, err
	}
	key := d.from + ">" + d.to
	d.f.mu.Lock()
	n := len(d.f.dialed[key])
	d.f.dialed[key] = append(d.f.dialed[key], dialedLink{l, time.Now()})
	d.f.mu.Unlock()
	return d.f.wrapped(d.from, &silenceableLink{
		Link:  l,
		out:   func(p []byte) bool { return d.f.isSilenced(key) || d.f.dropped(d.from, d.to, p) },
		in:    func(p []byte) bool { return d.f.isSilenced(d.from+"<"+d.to) || d.f.dropped(d.to, d.from, p) },
		limit: func() int { return d.f.limit(key) },
		health: func() transport.Report {
			if d.f.verdict == nil {
				return transport.Report{}
			}
			return d.f.verdict(d.from, d.to, n)
		},
	}), nil
}

type silenceableLink struct {
	transport.Link
	out, in func(frame []byte) bool
	limit   func() int
	health  func() transport.Report
}

func (l *silenceableLink) Health() transport.Report { return l.health() }

func (l *silenceableLink) WritePacket(p []byte) error {
	if max := l.limit(); max > 0 && len(p) > max {
		return fmt.Errorf("fabric: %w", transport.ErrPacketTooLong)
	}
	if l.out(p) {
		return transport.CheckPacketSize(p)
	}
	return l.Link.WritePacket(p)
}

// cut closes the dialer's end of every link from dialed to to, as a
// local error would, with no word to the far end: on a datagram transport
// the far end's stays open until its liveness rules close it.
func (f *fabric) cut(from, to string) {
	for _, l := range f.dials(from, to) {
		_ = l.Close()
	}
}

func (f *fabric) dials(from, to string) []dialedLink {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.dialed[from+">"+to])
}

// limitPath makes the links from dials to refuse packets longer than max,
// as a network path with a small MTU would.
func (f *fabric) limitPath(from, to string, max int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limits[from+">"+to] = max
}

func (f *fabric) limit(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.limits[key]
}

func (l *silenceableLink) ReadPacket(p []byte) (int, error) {
	for {
		n, err := l.Link.ReadPacket(p)
		if err != nil || !l.in(p[:n]) {
			return n, err
		}
	}
}

// rawBind drives a Bind the way WireGuard does, without WireGuard.
type rawBind struct {
	*path.Bind
	got chan received
}

type received struct {
	msg []byte
	ep  conn.Endpoint
}

func (f *fabric) bind(at string, peers ...path.Peer) *rawBind {
	f.t.Helper()
	b := &rawBind{Bind: f.node(at).NewBind(), got: make(chan received, 1024)}
	if err := b.SetPeers(peers); err != nil {
		f.t.Fatal(err)
	}
	fns, port, err := b.Open(0)
	if err != nil {
		f.t.Fatal(err)
	}
	if port != 0 || len(fns) != 1 {
		f.t.Fatalf("Open reported port %d and %d receive funcs", port, len(fns))
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		bufs := make([][]byte, b.BatchSize())
		for i := range bufs {
			bufs[i] = make([]byte, path.MaxMessageSize)
		}
		sizes := make([]int, len(bufs))
		eps := make([]conn.Endpoint, len(bufs))
		for {
			n, err := fns[0](bufs, sizes, eps)
			if errors.Is(err, net.ErrClosed) {
				return
			}
			for i := range n {
				b.got <- received{msg: bytes.Clone(bufs[i][:sizes[i]]), ep: eps[i]}
			}
		}
	}()
	f.t.Cleanup(func() {
		_ = b.Close()
		<-done
	})
	return b
}

func peer(name string, firstHops ...string) path.Peer {
	p := path.Peer{ID: id(name)}
	for _, h := range firstHops {
		p.FirstHops = append(p.FirstHops, id(h))
	}
	return p
}

func (b *rawBind) endpoint(t *testing.T, name string) conn.Endpoint {
	t.Helper()
	ep, err := b.ParseEndpoint(hexID(name))
	if err != nil {
		t.Fatal(err)
	}
	return ep
}

func (b *rawBind) send(t *testing.T, ep conn.Endpoint, msg string) {
	t.Helper()
	if err := b.Send([][]byte{wgMsg(msg)}, ep); err != nil {
		t.Fatalf("send %q: %v", msg, err)
	}
}

func (b *rawBind) sendWG(t *testing.T, ep conn.Endpoint, msg []byte) {
	t.Helper()
	if err := b.Send([][]byte{msg}, ep); err != nil {
		t.Fatalf("send %d-byte message: %v", len(msg), err)
	}
}

func (b *rawBind) current(peer string) string {
	hop, _, _ := b.Current(id(peer))
	return string(trimID(hop))
}

func trimID(id path.NodeID) []byte { return bytes.TrimRight(id[:], "\x00") }

// expect returns once the nodes that passed msg on have counted it too.
func (b *rawBind) expect(t *testing.T, msg string) received {
	t.Helper()
	select {
	case r := <-b.got:
		synctest.Wait()
		if tagOf(r.msg) != msg {
			t.Fatalf("got %q, want %q", tagOf(r.msg), msg)
		}
		return r
	case <-time.After(wait):
		t.Fatalf("%q never arrived", msg)
	}
	return received{}
}

// await waits for msg, passing over anything else still in flight.
func (b *rawBind) await(t *testing.T, msg string) received {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case r := <-b.got:
			if tagOf(r.msg) == msg {
				synctest.Wait()
				return r
			}
		case <-deadline:
			t.Fatalf("%q never arrived", msg)
		}
	}
}

func (b *rawBind) expectNothing(t *testing.T) {
	t.Helper()
	synctest.Wait()
	if r, ok := b.drain(); ok {
		t.Fatalf("got %q, want nothing", tagOf(r.msg))
	}
}

// one is the next message that has arrived.
func (b *rawBind) one() (received, bool) {
	select {
	case r := <-b.got:
		return r, true
	default:
		return received{}, false
	}
}

// drain empties what arrived so far and returns the last of it.
func (b *rawBind) drain() (received, bool) {
	var last received
	got := false
	for {
		select {
		case r := <-b.got:
			last, got = r, true
		default:
			return last, got
		}
	}
}
