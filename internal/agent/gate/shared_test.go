package gate

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

const (
	wait = 5 * time.Second
)

// fakeWorker is a worker in this process: its "sockets" queue what the
// gate forwards for a udp Listener (ListenForwarded) and send its
// replies back through the gate, as the real data socket does.
type fakeWorker struct {
	s     *shared
	space transport.SpaceID
	in    chan forwardedDatagram
	full  atomic.Bool // the worker is stuck: its socket is full
	got   atomic.Int64
	// streams gets the connections handed over, rebuilt from the passed
	// descriptor as the real worker does.
	streams   chan handedStream
	closeOnce sync.Once
	done      chan struct{}

	// For a worker serving every space (space zero): whose remote is whose.
	mu      sync.Mutex
	spaceOf map[netip.AddrPort]transport.SpaceID
}

// spaceSockets are a fake worker's sockets as one space's route sees them.
type spaceSockets struct {
	*fakeWorker
	space transport.SpaceID
}

func (s spaceSockets) TrySendDatagrams(m *ipc.Datagrams) error {
	s.mu.Lock()
	for _, f := range forwarded(m) {
		s.spaceOf[f.h.Remote] = s.space
	}
	s.mu.Unlock()
	return s.fakeWorker.TrySendDatagrams(m)
}

func (w *fakeWorker) socketsOf(space transport.SpaceID) *workerSockets {
	ss := spaceSockets{w, space}
	return &workerSockets{data: ss, control: ss}
}

type forwardedDatagram struct {
	h ipc.DatagramHeader
	d []byte
}

// forwarded is m as the worker reads it.
func forwarded(m *ipc.Datagrams) (all []forwardedDatagram) {
	err := ipc.EachRun(bytes.Clone(m.Payload()), func(h ipc.DatagramHeader, ds [][]byte) {
		for _, d := range ds {
			all = append(all, forwardedDatagram{h, d})
		}
	})
	if err != nil {
		panic(err)
	}
	return all
}

type handedStream struct {
	listener   uint32
	conn       net.Conn
	consumed   []byte
	target     net.Conn // nil unless the router handed one over
	targetRead []byte
	learned    []byte
}

func newFakeWorker(s *shared, space transport.SpaceID) *fakeWorker {
	return &fakeWorker{
		s: s, space: space, in: make(chan forwardedDatagram, 1024), streams: make(chan handedStream, 16), done: make(chan struct{}),
		spaceOf: map[netip.AddrPort]transport.SpaceID{},
	}
}

func (w *fakeWorker) sockets() *workerSockets { return &workerSockets{data: w, control: w} }

func (w *fakeWorker) TrySendDatagrams(m *ipc.Datagrams) error {
	if w.full.Load() {
		return ipc.ErrFull
	}
	for _, f := range forwarded(m) {
		w.in <- f
		w.got.Add(1)
	}
	return nil
}

func (w *fakeWorker) TrySend(m ipc.Message) error {
	st, f, tf, err := ipc.DecodeStream(m)
	if err != nil {
		return err
	}
	conn, err := net.FileConn(f) // a descriptor of its own, as SCM_RIGHTS gives
	if err != nil {
		return err
	}
	hs := handedStream{listener: st.Listener, conn: conn, consumed: bytes.Clone(st.Consumed), targetRead: bytes.Clone(st.TargetRead), learned: st.Learned}
	if tf != nil {
		if hs.target, err = net.FileConn(tf); err != nil {
			return err
		}
	}
	w.streams <- hs
	return nil
}

// The worker's view of the public socket, for udp's ListenForwarded.
func (w *fakeWorker) ReadBatch() ([]transport.Datagram, error) {
	select {
	case f := <-w.in:
		return []transport.Datagram{{B: f.d, From: net.UDPAddrFromAddrPort(f.h.Remote)}}, nil
	case <-w.done:
		return nil, net.ErrClosed
	}
}

func (w *fakeWorker) WriteBatch(ds [][]byte, addr net.Addr) error {
	// The worker can only name a listener it was forwarded from; the fake
	// serves the first one.
	var id uint32
	for k := range *w.s.byID.Load() {
		id = max(id, k)
	}
	remote := addr.(*net.UDPAddr).AddrPort()
	space := w.space
	if space == (transport.SpaceID{}) {
		w.mu.Lock()
		space = w.spaceOf[remote]
		w.mu.Unlock()
	}
	w.s.reply(space, ipc.DatagramHeader{Listener: id, Remote: remote}, ds)
	return nil
}

func (w *fakeWorker) Close() error {
	w.closeOnce.Do(func() { close(w.done) })
	return nil
}

func (w *fakeWorker) LocalAddr() net.Addr { return &net.UDPAddr{} }

func newTestShared(t *testing.T, transports ...transport.Transport) *shared {
	t.Helper()
	if len(transports) == 0 {
		transports = []transport.Transport{udp.New(udp.Options{})}
	}
	reg, err := transport.NewRegistry(transports...)
	if err != nil {
		t.Fatal(err)
	}
	s := newShared(reg, slog.New(slog.DiscardHandler), time.Now)
	t.Cleanup(s.closeSockets)
	return s
}

// closeSockets is what the end of the gate's process does.
func (s *shared) closeSockets() {
	for _, pl := range *s.byID.Load() {
		if pl.udp != nil {
			_ = pl.udp.Close()
		} else {
			_ = pl.ln.Close()
		}
	}
}

// listen serves on a socket of address, and returns the listener and where it is bound.
func listen(t *testing.T, s *shared, name, address string) (*publicListener, string) {
	t.Helper()
	l := Listener{ID: uint32(len(*s.byID.Load()) + 1), Transport: name}
	so := Socket{Listen: func() (net.Listener, error) { return net.Listen("tcp", address) }}
	if name == udp.Name {
		pc, err := net.ListenPacket("udp", address)
		if err != nil {
			t.Fatal(err)
		}
		so = Socket{Packets: pc.(*net.UDPConn)}
	}
	if err := s.serve(l, so); err != nil {
		t.Fatal(err)
	}
	pl := (*s.byID.Load())[l.ID]
	if pl.udp != nil {
		return pl, pl.udp.LocalAddr().String()
	}
	return pl, pl.ln.Addr().String()
}

// publicUDP is an open udp listener, and its camouflage.
type publicUDP struct {
	transporttest.Recorder // of what isn't a marker
	address                string
	markers                chan string
}

const marker = "a marker, nobody's"

func (p *publicUDP) Datagram(b []byte, from net.Addr) {
	if string(b) == marker {
		p.markers <- marker
		return
	}
	p.Recorder.Datagram(b, from)
}

// passed returns once the gate is done with what was sent to p so far:
// it takes datagrams in order, in batches, and a marker sent once an earlier one
// was turned away is in a later batch than what came before that.
func (p *publicUDP) passed(t *testing.T) {
	t.Helper()
	c, err := net.Dial("udp", p.address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	for range 2 {
		if _, err := c.Write([]byte(marker)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-p.markers:
		case <-time.After(wait):
			t.Fatal("a marker never reached the camouflage")
		}
	}
}

func listenUDP(t *testing.T, s *shared) *publicUDP {
	t.Helper()
	p := &publicUDP{markers: make(chan string, 1)}
	s.camouflage = p
	_, p.address = listen(t, s, udp.Name, "127.0.0.1:0")
	return p
}

func randomSpace() transport.SpaceID {
	var id transport.SpaceID
	_, _ = rand.Read(id[:])
	return id
}

// serve runs a worker's udp listener on w for space's links.
func serve(t *testing.T, w *fakeWorker, links ...transport.PeerLink) transport.Listener {
	t.Helper()
	l, err := udp.New(udp.Options{}).ListenForwarded(w, transport.Admission{Peers: transport.NewPeerTable(links...)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func dial(t *testing.T, address string, p transporttest.Peer) transport.Link {
	t.Helper()
	l, err := udp.New(udp.Options{}).Dial(context.Background(), address, transport.DialConfig{Credential: p.Credential})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func acceptLink(t *testing.T, l transport.Listener) (transport.Link, transport.Identity) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	link, id, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return link, id
}

func read(t *testing.T, l transport.Link) string {
	t.Helper()
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		buf := make([]byte, transport.MaxPacketSize)
		n, err := l.ReadPacket(buf)
		ch <- result{buf[:n], err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatal(r.err)
		}
		return string(r.b)
	case <-time.After(wait):
		t.Fatal("nothing to read")
		return ""
	}
}

// Two spaces behind one public socket: each worker gets only its own
// space's links, each link's space is the one its table was listed under
// (not what the entry said), and replies reach the dialers.
func TestWorkersGetOnlyTheirOwnLinks(t *testing.T) {
	s := newTestShared(t)
	public := listenUDP(t, s)
	spaceA, spaceB := randomSpace(), randomSpace()
	a, b := transporttest.SymmetricPeer(), transporttest.SymmetricPeer()
	// b's entry claims space A; it is listed in B's map, so it is B's.
	b.Peer.Space = spaceA
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{
		spaceA: {udp.Name: {a.PeerLink}},
		spaceB: {udp.Name: {b.PeerLink}},
	})
	workers := map[transport.SpaceID]*fakeWorker{}
	listeners := map[transport.SpaceID]transport.Listener{}
	for space, p := range map[transport.SpaceID]transporttest.Peer{spaceA: a, spaceB: b} {
		w := newFakeWorker(s, space)
		workers[space] = w
		s.attach(space, w.sockets())
		pl := p.PeerLink
		pl.Peer.Space = space // the worker's own map stamps its own space
		listeners[space] = serve(t, w, pl)
	}

	stranger := transporttest.SymmetricPeer()
	dialers := map[transport.SpaceID]transport.Link{}
	for space, p := range map[transport.SpaceID]transporttest.Peer{spaceA: a, spaceB: b} {
		dialers[space] = dial(t, public.address, p)
		if err := dialers[space].WritePacket([]byte("hello " + space.String())); err != nil {
			t.Fatal(err)
		}
	}
	if err := dial(t, public.address, stranger).WritePacket([]byte("let me in")); err != nil {
		t.Fatal(err)
	}
	for space, l := range listeners {
		link, id := acceptLink(t, l)
		if id.Space != space {
			t.Fatalf("worker of %s accepted %s", space, id)
		}
		if got := read(t, link); got != "hello "+space.String() {
			t.Fatalf("worker of %s read %q", space, got)
		}
		if err := link.WritePacket([]byte("reply " + space.String())); err != nil {
			t.Fatal(err)
		}
		if got := read(t, dialers[space]); got != "reply "+space.String() {
			t.Fatalf("dialer of %s read %q", space, got)
		}
	}
	public.Await(t, 1)
	for space, w := range workers {
		if got := w.got.Load(); got != 1 {
			t.Errorf("worker of %s was forwarded %d datagrams, want 1", space, got)
		}
		if c := s.counters(space); c.Forwarded != 1 || c.Replies != 1 || c.RepliesNotAllowed != 0 {
			t.Errorf("space %s: %+v", space, c)
		}
	}
	if li := s.counts(); len(li) != 1 || li[0].Routed != 2 || li[0].Unauthenticated != 1 {
		t.Errorf("listener: %+v", li)
	}
}

// Nothing that fails authentication is forwarded: unknown credentials,
// forgeries, junk, and a space with no map entry for the transport.
func TestBadCredentialsNeverReachAWorker(t *testing.T) {
	s := newTestShared(t)
	public := listenUDP(t, s)
	space := randomSpace()
	good := transporttest.SymmetricPeer()
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{space: {udp.Name: {good.PeerLink}}})
	w := newFakeWorker(s, space)
	s.attach(space, w.sockets())

	sent := 0
	// A dialer with an unknown secret.
	if err := dial(t, public.address, transporttest.SymmetricPeer()).WritePacket([]byte("x")); err != nil {
		t.Fatal(err)
	}
	sent++
	// Junk of every size around the transport's.
	raw, err := net.Dial("udp", public.address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	for _, n := range []int{1, 16, udp.Overhead, udp.Overhead + 100, 1400} {
		junk := make([]byte, n)
		_, _ = rand.Read(junk)
		if _, err := raw.Write(junk); err != nil {
			t.Fatal(err)
		}
		sent++
	}
	// A real datagram of the good peer, with one bit flipped: capture it
	// on the way by listening on a socket of our own.
	capture, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = capture.Close() }()
	if err := dial(t, capture.LocalAddr().String(), good).WritePacket([]byte("genuine")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	_ = capture.SetReadDeadline(time.Now().Add(wait))
	n, _, err := capture.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		forged := bytes.Clone(buf[:n])
		forged[i] ^= 0x10
		if _, err := raw.Write(forged); err != nil {
			t.Fatal(err)
		}
		sent++
		if sent%16 == 0 { // in batches the socket has room for, so none is lost
			public.Await(t, int64(sent))
		}
	}
	public.Await(t, int64(sent))
	if got := w.got.Load(); got != 0 {
		t.Fatalf("the worker was forwarded %d unauthenticated datagrams", got)
	}
	// The genuine one goes through, so the forgeries weren't refused for
	// another reason.
	if _, err := raw.Write(buf[:n]); err != nil {
		t.Fatal(err)
	}
	if public.passed(t); w.got.Load() != 1 {
		t.Fatal("the genuine datagram wasn't forwarded")
	}
}

// A stuck worker (its socket full) loses its own space's datagrams, and the
// other space's flow on the same public socket goes on.
func TestAStuckWorkerStallsOnlyItsSpace(t *testing.T) {
	s := newTestShared(t)
	public := listenUDP(t, s)
	stuck, live := randomSpace(), randomSpace()
	ps, pl := transporttest.SymmetricPeer(), transporttest.SymmetricPeer()
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{stuck: {udp.Name: {ps.PeerLink}}, live: {udp.Name: {pl.PeerLink}}})
	ws, wl := newFakeWorker(s, stuck), newFakeWorker(s, live)
	ws.full.Store(true)
	s.attach(stuck, ws.sockets())
	s.attach(live, wl.sockets())
	l := serve(t, wl, pl.PeerLink)
	ds, dl := dial(t, public.address, ps), dial(t, public.address, pl)

	link, _ := acceptLink(t, func() transport.Listener {
		_ = dl.WritePacket([]byte("first"))
		return l
	}())
	if got := read(t, link); got != "first" {
		t.Fatalf("read %q", got)
	}
	got := make(chan string, 64)
	go func() {
		buf := make([]byte, transport.MaxPacketSize)
		for {
			n, err := link.ReadPacket(buf)
			if err != nil {
				return
			}
			got <- string(buf[:n])
		}
	}()
	// The flood can overflow the shared socket, which loses the live
	// space's datagram as often as the stuck one's: that's the network.
	// It is resent until it arrives; a stall would never let it through.
	stillHere := func(i int) {
		want := fmt.Sprintf("still here %d", i)
		for deadline := time.Now().Add(wait); time.Now().Before(deadline); {
			if err := dl.WritePacket([]byte(want)); err != nil {
				t.Fatal(err)
			}
			for resend := time.After(100 * time.Millisecond); ; {
				select {
				case g := <-got:
					if g == want {
						return
					}
					continue // an earlier one, resent
				case <-resend:
				}
				break
			}
		}
		t.Fatalf("%q never came through", want)
	}
	for i := range 2000 {
		_ = ds.WritePacket([]byte("to the stuck worker"))
		if i%100 == 0 {
			stillHere(i)
		}
	}
	if c := s.counters(stuck); c.WorkerFull == 0 || c.Forwarded != 0 {
		t.Fatalf("stuck space: %+v", c)
	}
}

// Datagrams of two spaces that arrive together, even from one address, each
// reach their own space's worker only, in order, and what is nobody's among them
// neither.
func TestABatchIsSplitBySpace(t *testing.T) {
	s := newTestShared(t)
	public := listenUDP(t, s)
	capture, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = capture.Close() }()
	_ = capture.SetReadDeadline(time.Now().Add(wait))
	const each = 5
	var sealed [2][][]byte
	var links [2]transport.PeerLink
	spaces := [2]transport.SpaceID{randomSpace(), randomSpace()}
	for i := range spaces {
		p := transporttest.SymmetricPeer()
		links[i] = p.PeerLink
		l := dial(t, capture.LocalAddr().String(), p)
		for n := range each {
			if err := l.WritePacket([]byte{byte(i), byte(n)}); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 2048)
			got, _, err := capture.ReadFrom(buf)
			if err != nil {
				t.Fatal(err)
			}
			sealed[i] = append(sealed[i], buf[:got])
		}
	}
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{
		spaces[0]: {udp.Name: {links[0]}}, spaces[1]: {udp.Name: {links[1]}},
	})
	var workers [2]*fakeWorker
	for i, space := range spaces {
		workers[i] = newFakeWorker(s, space)
		s.attach(space, workers[i].sockets())
	}
	var ds [][]byte
	for n := range each {
		junk := bytes.Clone(sealed[0][n])
		junk[len(junk)-1] ^= 1
		ds = append(ds, sealed[0][n], junk, sealed[1][n])
	}
	client := transport.NewBatchConn(capture.(*net.UDPConn))
	to, err := net.ResolveUDPAddr("udp", public.address)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.WriteBatch(ds, to); err != nil {
		t.Fatal(err)
	}
	for i, w := range workers {
		for n := range each {
			select {
			case f := <-w.in:
				if !bytes.Equal(f.d, sealed[i][n]) {
					t.Fatalf("space %d: datagram %d isn't its own next one", i, n)
				}
			case <-time.After(wait):
				t.Fatalf("space %d: datagram %d never came", i, n)
			}
		}
	}
	public.Await(t, each)
	public.passed(t)
	for i, w := range workers {
		if n := w.got.Load(); n != each {
			t.Errorf("space %d's worker got %d datagrams, want %d", i, n, each)
		}
		if c := s.counters(spaces[i]); c.Forwarded != each {
			t.Errorf("space %d: counted %d forwarded, want %d", i, c.Forwarded, each)
		}
	}
}

// A worker that goes while a batch for it is being gathered takes the batch with it.
func TestAWorkerGoneWithABatchInFlight(t *testing.T) {
	s := newTestShared(t)
	space := randomSpace()
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{space: {udp.Name: {transporttest.SymmetricPeer().PeerLink}}})
	w := newFakeWorker(s, space)
	detach := s.attach(space, w.sockets())
	var out outgoing
	for range 3 {
		s.forward(&out, (*s.routes.Load())[space], 1, transport.Identity{}, netip.MustParseAddrPort("192.0.2.1:1"), []byte("in flight"))
	}
	detach()
	s.flush(&out)
	if c := s.counters(space); w.got.Load() != 0 || c.NoWorker != 3 || c.Forwarded != 0 {
		t.Fatalf("the worker got %d, counters %+v; want 3 dropped for no worker", w.got.Load(), c)
	}
	s.flush(&out)
	if c := s.counters(space); c.NoWorker != 3 {
		t.Fatalf("a batch was counted twice: %+v", c)
	}
}

// A worker may only answer: a datagram to anyone its own links' live
// datagrams didn't come from (a stranger, another space's dialer), or
// through a listener that isn't there, never leaves the public socket; a
// reply to its own dialer does.
func TestWorkersOnlyAnswer(t *testing.T) {
	s := newTestShared(t)
	public := listenUDP(t, s)
	space, other := randomSpace(), randomSpace()
	p, q := transporttest.SymmetricPeer(), transporttest.SymmetricPeer()
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{space: {udp.Name: {p.PeerLink}}, other: {udp.Name: {q.PeerLink}}})
	w := newFakeWorker(s, space)
	s.attach(space, w.sockets())
	s.attach(other, newFakeWorker(s, other).sockets())

	victim, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = victim.Close() }()
	if err := dial(t, public.address, q).WritePacket([]byte("other")); err != nil {
		t.Fatal(err)
	}
	mine := dial(t, public.address, p)
	if err := mine.WritePacket([]byte("mine")); err != nil {
		t.Fatal(err)
	}
	var fromMine, fromOther ipc.DatagramHeader
	select {
	case f := <-w.in:
		fromMine = f.h
	case <-time.After(wait):
		t.Fatal("nothing forwarded")
	}
	if public.passed(t); s.counters(other).Forwarded != 1 {
		t.Fatalf("waiting for the other space's datagram: %+v", s.counters(other))
	}
	for key := range (*s.routes.Load())[other].remotesForTest() {
		fromOther = ipc.DatagramHeader{Listener: key.listener, Remote: key.addr}
	}
	if !fromOther.Remote.IsValid() || fromOther.Remote == fromMine.Remote {
		t.Fatalf("the other dialer's address %v, mine %v", fromOther.Remote, fromMine.Remote)
	}
	to := netip.MustParseAddrPort(victim.LocalAddr().String())
	for _, h := range []ipc.DatagramHeader{
		{Listener: fromMine.Listener, Remote: to},               // a stranger
		{Listener: fromMine.Listener, Remote: fromOther.Remote}, // another space's peer
	} {
		s.reply(space, h, [][]byte{[]byte("spam")})
	}
	s.reply(space, ipc.DatagramHeader{Listener: fromMine.Listener + 1, Remote: fromMine.Remote}, [][]byte{[]byte("spam")})
	c := s.counters(space)
	if c.RepliesNotAllowed != 2 || c.RepliesNoListener != 1 || c.Replies != 0 {
		t.Fatalf("counters %+v, want 2 not allowed and 1 without a listener", c)
	}
	// Ours is the first it gets.
	ours, err := net.Dial("udp", victim.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ours.Close() }()
	if _, err := ours.Write([]byte(marker)); err != nil {
		t.Fatal(err)
	}
	_ = victim.SetReadDeadline(time.Now().Add(wait))
	buf := make([]byte, 64)
	if n, _, err := victim.ReadFrom(buf); err != nil || string(buf[:n]) != marker {
		t.Fatalf("someone who never wrote to a worker got %q from it (%v)", buf[:n], err)
	}
	// The same call, to its own dialer, goes out (named IPv4-mapped, too).
	mapped := netip.AddrPortFrom(netip.AddrFrom16(fromMine.Remote.Addr().As16()), fromMine.Remote.Port())
	s.reply(space, ipc.DatagramHeader{Listener: fromMine.Listener, Remote: mapped}, [][]byte{[]byte("not a valid datagram")})
	if c := s.counters(space); c.Replies != 1 {
		t.Fatalf("a reply to the worker's own dialer: %+v", c)
	}
}

// answeringWorker answers every datagram before the gate's hand-off
// returns, as a worker process can.
type answeringWorker struct {
	*fakeWorker
}

func (w answeringWorker) TrySendDatagrams(m *ipc.Datagrams) error {
	for _, f := range forwarded(m) {
		w.s.reply(w.space, f.h, [][]byte{[]byte("answer")})
	}
	return w.fakeWorker.TrySendDatagrams(m)
}

// The worker is another process: its answer can reach the gate
// before forwarding the question has returned, and still goes out.
func TestAnAnswerMayBeatTheHandOff(t *testing.T) {
	s := newTestShared(t)
	public := listenUDP(t, s)
	space := randomSpace()
	p := transporttest.SymmetricPeer()
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{space: {udp.Name: {p.PeerLink}}})
	w := answeringWorker{newFakeWorker(s, space)}
	s.attach(space, &workerSockets{data: w, control: w})
	if err := dial(t, public.address, p).WritePacket([]byte("question")); err != nil {
		t.Fatal(err)
	}
	if public.passed(t); s.counters(space).Forwarded != 1 {
		t.Fatalf("waiting for the question forwarded: %+v", s.counters(space))
	}
	if c := s.counters(space); c.Replies != 1 || c.RepliesNotAllowed != 0 {
		t.Fatalf("counters %+v, want the answer sent", c)
	}
}

// A replay of a link's genuine datagram, from anywhere, is dropped before
// it reaches the worker and gives the worker no
// new address to send to.
func TestReplaysCostNothing(t *testing.T) {
	s := newTestShared(t)
	public := listenUDP(t, s)
	space := randomSpace()
	p := transporttest.SymmetricPeer()
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{space: {udp.Name: {p.PeerLink}}})
	w := newFakeWorker(s, space)
	s.attach(space, w.sockets())

	// A passive tap's copy of a genuine datagram.
	capture, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = capture.Close() }()
	if err := dial(t, capture.LocalAddr().String(), p).WritePacket(make([]byte, 1000)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	_ = capture.SetReadDeadline(time.Now().Add(wait))
	n, _, err := capture.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	genuine := buf[:n]
	var senders []net.Conn
	for range 3 {
		c, err := net.Dial("udp", public.address)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if _, err := c.Write(genuine); err != nil {
			t.Fatal(err)
		}
		senders = append(senders, c)
	}
	if public.passed(t); s.counters(space).Replayed != 2 {
		t.Fatalf("waiting for the replays counted: %+v", s.counters(space))
	}
	if w.got.Load() != 1 {
		t.Fatalf("forwarded %d, want the first only", w.got.Load())
	}
	if remotes := (*s.routes.Load())[space].remotesForTest(); len(remotes) != 1 {
		t.Fatalf("remembered %v, want the first sender only", remotes)
	}
	for _, c := range senders[1:] {
		s.reply(space, ipc.DatagramHeader{Listener: 1, Remote: netip.MustParseAddrPort(c.LocalAddr().String())}, [][]byte{[]byte("x")})
	}
	if c := s.counters(space); c.RepliesNotAllowed != 2 {
		t.Fatalf("replies to the replayers: %+v", c)
	}
}

// A restart of the gate, which starts the transport's router afresh while
// a tap's capture is still fresh, doesn't let the capture through: replayed
// to the new gate it reaches no worker and
// gives the worker no address to answer, while the dialer, sending on with
// the same sender, is forwarded at once (TP-069).
func TestReplaysAfterARestartCostNothing(t *testing.T) {
	var ahead atomic.Int64 // the test's clock: real time, moved forward by the restart
	now := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	p := transporttest.SymmetricPeer()
	space := randomSpace()
	start := func() (*shared, *fakeWorker, *publicUDP) {
		s := newTestShared(t, udp.New(udp.Options{Now: now}))
		public := listenUDP(t, s)
		s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{space: {udp.Name: {p.PeerLink}}})
		w := newFakeWorker(s, space)
		s.attach(space, w.sockets())
		return s, w, public
	}

	// The dialer sends through a passive tap, which keeps a copy.
	capture, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = capture.Close() }()
	client, err := udp.New(udp.Options{Now: now}).Dial(context.Background(), capture.LocalAddr().String(), transport.DialConfig{Credential: p.Credential})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	captureNext := func() []byte {
		t.Helper()
		if err := client.WritePacket(make([]byte, 1000)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 2048)
		_ = capture.SetReadDeadline(time.Now().Add(wait))
		n, _, err := capture.ReadFrom(buf)
		if err != nil {
			t.Fatal(err)
		}
		return buf[:n]
	}
	send := func(address string, d []byte) net.Conn {
		t.Helper()
		c, err := net.Dial("udp", address)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		if _, err := c.Write(d); err != nil {
			t.Fatal(err)
		}
		return c
	}

	first, w, public := start()
	genuine := captureNext()
	send(public.address, genuine)
	if public.passed(t); w.got.Load() != 1 {
		t.Fatalf("waiting for the genuine datagram forwarded: %+v", first.counters(space))
	}
	first.closeSockets()

	ahead.Store(int64(time.Second)) // the restart ends in a later second than the capture
	s, w, public := start()
	replayer := send(public.address, genuine)
	if public.passed(t); s.counters(space).Stale != 1 {
		t.Fatalf("waiting for the replay counted: %+v", s.counters(space))
	}
	if w.got.Load() != 0 {
		t.Fatalf("forwarded %d, want nothing", w.got.Load())
	}
	if remotes := (*s.routes.Load())[space].remotesForTest(); len(remotes) != 0 {
		t.Fatalf("remembered %v, want no address", remotes)
	}
	s.reply(space, ipc.DatagramHeader{Listener: 1, Remote: netip.MustParseAddrPort(replayer.LocalAddr().String())}, [][]byte{[]byte("x")})
	if c := s.counters(space); c.RepliesNotAllowed != 1 || c.Replies != 0 {
		t.Fatalf("a reply to the replayer: %+v", c)
	}

	send(public.address, captureNext())
	if public.passed(t); w.got.Load() != 1 {
		t.Fatalf("waiting for the dialer's next datagram forwarded: %+v", s.counters(space))
	}
}

// remotesForTest lists the remote ends the space may answer.
func (r *route) remotesForTest() map[replyKey]netip.AddrPort {
	r.peers.mu.Lock()
	defer r.peers.mu.Unlock()
	out := map[replyKey]netip.AddrPort{}
	for k, rm := range r.peers.remotes {
		out[k] = rm.to
	}
	return out
}

// A link keeps its latest few remote ends; more evict its own oldest,
// never another link's; ends expire with the window.
func TestReplyPeersPerLink(t *testing.T) {
	r := &route{peers: newReplyPeers()}
	at := time.Unix(1_000_000, 0)
	addr := func(i int) netip.AddrPort {
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 0, 2, byte(i)}), uint16(1000+i))
	}
	// The busy one is the place that the quiet one's node came by.
	quietLink, busyLink := transport.Identity{Node: transport.NodeID{1}}, transport.Identity{Node: transport.NodeID{1}, Place: true}
	r.peers.remember(quietLink, keyOf(1, addr(0)), addr(0), at)
	evicted := 0
	for i := 1; i <= 100; i++ {
		if r.peers.remember(busyLink, keyOf(1, addr(i)), addr(i), at.Add(time.Duration(i)*time.Millisecond)) {
			evicted++
		}
	}
	now := at.Add(time.Second)
	if _, ok := r.peers.replyTo(keyOf(1, addr(0)), now); !ok {
		t.Fatal("a busy link displaced another link's remote end")
	}
	for i := 1; i <= 100; i++ {
		if _, ok := r.peers.replyTo(keyOf(1, addr(i)), now); ok != (i > 100-replyPeersPerLink) {
			t.Fatalf("remote %d: allowed %v", i, ok)
		}
	}
	if got := evicted; got != 100-replyPeersPerLink {
		t.Fatalf("%d evictions reported, want %d", got, 100-replyPeersPerLink)
	}
	// Held by both links: kept until both let go.
	r.peers.remember(quietLink, keyOf(1, addr(100)), addr(100), now)
	for i := 200; i < 200+replyPeersPerLink; i++ {
		r.peers.remember(busyLink, keyOf(1, addr(i)), addr(i), now)
	}
	if _, ok := r.peers.replyTo(keyOf(1, addr(100)), now); !ok {
		t.Fatal("a remote end two links hold went with one of them")
	}
	// Expiry: refreshed ends stay, the rest go once the window passes.
	later := now.Add(replyWindow + replySweep)
	r.peers.remember(quietLink, keyOf(1, addr(0)), addr(0), later)
	if _, ok := r.peers.replyTo(keyOf(1, addr(0)), later); !ok {
		t.Fatal("a refreshed end expired")
	}
	if _, ok := r.peers.replyTo(keyOf(1, addr(200)), later); ok {
		t.Fatal("an end past the window still allowed")
	}
	if len(r.peers.links[busyLink].entriesForTest()) != 0 || len(r.peers.remotes) != 1 {
		t.Fatalf("after the sweep: %d remote ends left, want 1", len(r.peers.remotes))
	}
	// A link-local remote's zone is kept for the reply.
	zoned := netip.MustParseAddrPort("[fe80::1%eth0]:51820")
	r.peers.remember(quietLink, keyOf(1, zoned), zoned, later)
	if to, ok := r.peers.replyTo(keyOf(1, netip.MustParseAddrPort("[fe80::1]:51820")), later); !ok || to != zoned {
		t.Fatalf("a reply to a zoned remote goes to %v (%v)", to, ok)
	}
}

func (lr *linkRemotes) entriesForTest() []replyKey {
	if lr == nil {
		return nil
	}
	var out []replyKey
	for i := range lr.n {
		out = append(out, lr.entries[i].key)
	}
	return out
}

// One space's link churning through new source addresses as fast as it can
// (each a fresh, authenticated sender) doesn't hold up another space's
// traffic on the same socket; the churn stays within its own link's cap.
func TestASourceFloodStallsNoOtherSpace(t *testing.T) {
	s := newTestShared(t)
	public := listenUDP(t, s)
	noisy, calm := randomSpace(), randomSpace()
	pn, pc := transporttest.SymmetricPeer(), transporttest.SymmetricPeer()
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{noisy: {udp.Name: {pn.PeerLink}}, calm: {udp.Name: {pc.PeerLink}}})
	wn, wc := newFakeWorker(s, noisy), newFakeWorker(s, calm)
	s.attach(noisy, wn.sockets())
	s.attach(calm, wc.sockets())
	go func() { // the noisy worker drains, so its socket never fills
		for {
			select {
			case <-wn.in:
			case <-wn.done:
				return
			}
		}
	}()
	defer func() { _ = wn.Close() }()
	l := serve(t, wc, pc.PeerLink)
	d := dial(t, public.address, pc)
	_ = d.WritePacket([]byte("ping"))
	link, _ := acceptLink(t, l)
	read(t, link)

	stop := make(chan struct{})
	var sources atomic.Int64
	var wg sync.WaitGroup
	wg.Go(func() {
		tr := udp.New(udp.Options{})
		for {
			select {
			case <-stop:
				return
			default:
			}
			l, err := tr.Dial(context.Background(), public.address, transport.DialConfig{Credential: pn.Credential})
			if err != nil {
				continue
			}
			_ = l.WritePacket([]byte("new source"))
			_ = l.Close()
			sources.Add(1)
		}
	})
	// Ping-pong: the worker answers every ping it gets. Datagrams lost to
	// the flood (the shared socket's buffer overflowing is the network's
	// business, not the reply table's) are sent again after resend.
	go func() {
		buf := make([]byte, 64)
		for {
			n, err := link.ReadPacket(buf)
			if err != nil {
				return
			}
			_ = link.WritePacket(buf[:n])
		}
	}()
	pongs := make(chan string, 16)
	go func() {
		buf := make([]byte, 64)
		for {
			n, err := d.ReadPacket(buf)
			if err != nil {
				return
			}
			pongs <- string(buf[:n])
		}
	}()
	const resend = 50 * time.Millisecond
	var rtts []time.Duration
	lost := 0
	for i := 0; i < 50 || sources.Load() <= 2*replyPeersPerLink; i++ {
		ping := fmt.Sprintf("ping %d", i)
		start := time.Now()
		for got := ""; got != ping; {
			if time.Since(start) > wait {
				t.Fatalf("%s never came back", ping)
			}
			if err := d.WritePacket([]byte(ping)); err != nil {
				t.Fatal(err)
			}
			select {
			case got = <-pongs:
			case <-time.After(resend):
				lost++
			}
		}
		rtts = append(rtts, time.Since(start))
	}
	close(stop)
	wg.Wait()
	slices.Sort(rtts)
	c := s.counters(noisy)
	p99 := rtts[len(rtts)*99/100]
	t.Logf("calm space round trips during a flood of %d new sources: median %v, p99 %v, max %v, %d of %d resent; the noisy link evicted %d of its own",
		sources.Load(), rtts[len(rtts)/2], p99, rtts[len(rtts)-1], lost, len(rtts), c.ReplyPeersEvicted)
	if n := len((*s.routes.Load())[noisy].remotesForTest()); n > replyPeersPerLink {
		t.Fatalf("the noisy link holds %d remote ends", n)
	}
	if c.ReplyPeersEvicted == 0 {
		t.Fatal("no eviction counted")
	}
	// Every ping came back (or the loop failed); a stall would show in the
	// median, not only in the resent tail. Unloaded, the median is well
	// under a millisecond, but on a machine busy with other tests the
	// scheduler alone can add tens of them, so the bound is the resend
	// interval: above it, most pings were stuck long enough to be sent
	// again, which is a stall, not a slow machine.
	if median := rtts[len(rtts)/2]; median > resend {
		t.Fatalf("the calm space's median round trip was %v", median)
	}
}

// Datagrams for a space whose worker isn't running (between restarts) are
// dropped and counted, and flow again once the next incarnation attaches;
// a detached incarnation never gets more.
func TestRoutesFollowTheCurrentIncarnation(t *testing.T) {
	s := newTestShared(t)
	public := listenUDP(t, s)
	space := randomSpace()
	p := transporttest.SymmetricPeer()
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{space: {udp.Name: {p.PeerLink}}})
	d := dial(t, public.address, p)

	if err := d.WritePacket([]byte("nobody home")); err != nil {
		t.Fatal(err)
	}
	if public.passed(t); s.counters(space).NoWorker != 1 {
		t.Fatalf("waiting for the drop: %+v", s.counters(space))
	}
	first := newFakeWorker(s, space)
	detach := s.attach(space, first.sockets())
	if err := d.WritePacket([]byte("one")); err != nil {
		t.Fatal(err)
	}
	if public.passed(t); first.got.Load() != 1 {
		t.Fatalf("waiting for the first incarnation: %+v", s.counters(space))
	}
	second := newFakeWorker(s, space)
	detach()
	s.attach(space, second.sockets())
	detach() // the old incarnation's late cleanup leaves the new one attached
	if err := d.WritePacket([]byte("two")); err != nil {
		t.Fatal(err)
	}
	if public.passed(t); second.got.Load() != 1 {
		t.Fatalf("waiting for the second incarnation: %+v", s.counters(space))
	}
	if first.got.Load() != 1 {
		t.Fatal("a detached incarnation was forwarded more")
	}
	// A space that left is unreachable at once.
	s.setSpaces(nil)
	if err := d.WritePacket([]byte("three")); err != nil {
		t.Fatal(err)
	}
	public.Await(t, 1)
	if second.got.Load() != 1 {
		t.Fatal("a space that left was forwarded more")
	}
}

func TestExpiredLinksGo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg, err := transport.NewRegistry(udp.New(udp.Options{}))
		if err != nil {
			t.Fatal(err)
		}
		s := newShared(reg, slog.New(slog.DiscardHandler), time.Now)
		previous := transporttest.SymmetricPeer().PeerLink
		previous.Until = time.Now().Add(time.Hour)
		s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{{1}: {udp.Name: {transporttest.SymmetricPeer().PeerLink, previous}}})
		left := func() int {
			links, _ := s.tables[udp.Name].Snapshot()
			return len(links)
		}
		s.dropExpired()
		if n := left(); n != 2 {
			t.Fatalf("%d links before the end, want 2", n)
		}
		bubble.Pass(time.Hour)
		s.dropExpired()
		if n := left(); n != 1 {
			t.Fatalf("%d links after the end, want 1", n)
		}
	})
}

// One secret listed by two spaces is nobody's: both entries are dropped and
// reported, rather than one space guessed.
func TestASecretTwoSpacesShareIsRefused(t *testing.T) {
	s := newTestShared(t)
	public := listenUDP(t, s)
	a, b := randomSpace(), randomSpace()
	p := transporttest.SymmetricPeer()
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{a: {udp.Name: {p.PeerLink}}, b: {udp.Name: {p.PeerLink}}})
	wa, wb := newFakeWorker(s, a), newFakeWorker(s, b)
	s.attach(a, wa.sockets())
	s.attach(b, wb.sockets())
	if err := dial(t, public.address, p).WritePacket([]byte("whose?")); err != nil {
		t.Fatal(err)
	}
	public.Await(t, 1)
	if wa.got.Load()+wb.got.Load() != 0 {
		t.Fatal("a shared secret was routed")
	}
	if n := s.counts()[0].Refused; n != 2 {
		t.Fatalf("%d links refused, want both spaces' entries", n)
	}
}

// Behind the gate, udp passes the conformance
// suite: every space's links reach the one in-process worker serving them
// all, and its replies leave through the public socket.
func TestConformanceBehindTheGate(t *testing.T) {
	tr := udp.New(udp.Options{})
	transporttest.Run(t, transporttest.Harness{
		Listen: func(t *testing.T, address string, peers transport.Peers, camouflage transport.Camouflage) (transport.Listener, transporttest.Endpoint) {
			if address == "" {
				address = "127.0.0.1:0"
			}
			reg, _ := transport.NewRegistry(tr)
			s := newShared(reg, slog.New(slog.DiscardHandler), time.Now)
			s.camouflage = camouflage
			_, public := listen(t, s, udp.Name, address)
			w := newFakeWorker(s, transport.SpaceID{})
			// The suite's peers each have a space of their own; the one
			// worker serves them all, and follows the table's changes.
			prev := map[transport.SpaceID]map[string][]transport.PeerLink{}
			follow := func(links []transport.PeerLink) {
				bySpace := map[transport.SpaceID]map[string][]transport.PeerLink{}
				for _, pl := range links {
					if bySpace[pl.Peer.Space] == nil {
						bySpace[pl.Peer.Space] = map[string][]transport.PeerLink{}
					}
					bySpace[pl.Peer.Space][udp.Name] = append(bySpace[pl.Peer.Space][udp.Name], pl)
				}
				// As the node does: a new space's worker is attached
				// before its links authenticate; the others keep theirs.
				first := maps.Clone(prev)
				for space := range bySpace {
					if _, ok := first[space]; !ok {
						first[space] = nil
					}
				}
				s.setSpaces(first)
				for space := range bySpace {
					s.attach(space, w.socketsOf(space))
				}
				s.setSpaces(bySpace)
				prev = bySpace
			}
			links, changed := peers.Snapshot()
			follow(links)
			// The worker's table changes last, so what the suite sees of a
			// change there says the gate has it too.
			own := transport.NewPeerTable(links...)
			go func() {
				for {
					select {
					case <-w.done:
						return
					case <-changed:
					}
					links, changed = peers.Snapshot()
					follow(links)
					own.Set(links)
				}
			}()
			l, err := tr.ListenForwarded(&closingWorker{fakeWorker: w, s: s}, transport.Admission{Peers: own, Camouflage: camouflage})
			if err != nil {
				t.Fatal(err)
			}
			return l, transporttest.Endpoint{Address: public}
		},
		Dialer: tr.Dialer(),
	})
}

// closingWorker takes the node down with the worker's listener, as the
// suite expects of a listener.
type closingWorker struct {
	*fakeWorker
	s *shared
}

func (c *closingWorker) Close() error {
	_ = c.fakeWorker.Close()
	c.s.closeSockets()
	return nil
}

// lineTransport is a stream transport for the handoff's tests: a
// connection starts with its credential and a newline. With a target, an
// authenticated connection is handed over with a connection to it, as
// reality hands over its target, and "early" as read from it. What it
// turns away goes to camo. With waited, a connection waits on its dialer
// outside the routing work (RouteStream calls waiting before reading), as
// reality's does once its mirror is up, and is sent on waited once its
// waiting returned. Every connection a test makes sends once on waited,
// the member's included, so its buffer must hold that many.
type lineTransport struct {
	target string
	camo   transport.Camouflage
	waited chan struct{}
}

func (lineTransport) Name() string                   { return "line" }
func (lineTransport) Dialer() transport.Dialer       { return nil }
func (lineTransport) Overhead(transport.Shaping) int { return 0 }
func (lineTransport) DefaultTiming() transport.Timing {
	return transport.Timing{IdleCheckMin: transport.MinIdleCheck, IdleCheckMax: transport.MinIdleCheck}
}
func (lineTransport) Configure(json.RawMessage) error                  { return nil }
func (lineTransport) Target([]byte) (netip.AddrPort, error)            { return netip.AddrPort{}, nil }
func (lineTransport) Network() string                                  { return "tcp" }
func (lineTransport) CheckEndpoint(string, transport.DialConfig) error { return nil }
func (lineTransport) CheckInbound(transport.PeerLink) error            { return nil }
func (lineTransport) Listen(context.Context, transport.ListenConfig, transport.Admission) (transport.Listener, error) {
	return nil, errors.ErrUnsupported
}
func (lt lineTransport) ListenStream(_ context.Context, _ []byte, listen func() (net.Listener, error), r transport.StreamRouter) (transport.StreamListener, error) {
	lr, ok := r.(lineRouter)
	if !ok {
		return nil, fmt.Errorf("a %T", r)
	}
	ln, err := listen()
	return lineListener{Listener: ln, lt: lt, peers: lr.peers}, err
}
func (lineTransport) Handoff(string, []byte, transport.Admission) (transport.HandoffListener, error) {
	return nil, errors.ErrUnsupported
}
func (lt lineTransport) StreamRouter(peers transport.Peers) transport.StreamRouter {
	return lineRouter{peers}
}

type lineRouter struct{ peers transport.Peers }

func (lineRouter) Rejected() []transport.PeerError { return nil }

type lineListener struct {
	net.Listener
	lt    lineTransport
	peers transport.Peers
}

func (l lineListener) Camouflage() transport.Camouflage {
	if l.lt.camo == nil {
		return transport.Drop{}
	}
	return l.lt.camo
}

func (l lineListener) RouteStream(conn net.Conn, serves func(transport.Identity) bool, waiting func()) (transport.StreamHandoff, transport.StreamVerdict) {
	if l.lt.waited != nil {
		waiting()
		l.lt.waited <- struct{}{}
	}
	// Byte by byte: whatever is read is consumed and must be reported.
	var line []byte
	b := make([]byte, 1)
	for len(line) < 64 && !bytes.HasSuffix(line, []byte("\n")) {
		if _, err := conn.Read(b); err != nil {
			l.Camouflage().Stream(conn, line)
			return transport.StreamHandoff{}, transport.StreamUnknown
		}
		line = append(line, b[0])
	}
	links, _ := l.peers.Snapshot()
	for _, pl := range links {
		if !bytes.Equal(pl.Verifier, bytes.TrimSuffix(line, []byte("\n"))) {
			continue
		}
		if !serves(pl.Peer) {
			l.Camouflage().Stream(conn, line)
			return transport.StreamHandoff{Peer: pl.Peer}, transport.StreamUnserved
		}
		h := transport.StreamHandoff{Peer: pl.Peer, Conn: conn, Consumed: line, Learned: []byte("learned")}
		if l.lt.target != "" {
			var err error
			if h.Target, err = net.Dial("tcp", l.lt.target); err != nil {
				l.Camouflage().Stream(conn, line)
				return transport.StreamHandoff{}, transport.StreamUnknown
			}
			h.TargetRead = []byte("early")
		}
		return h, transport.StreamRouted
	}
	l.Camouflage().Stream(conn, line)
	return transport.StreamHandoff{}, transport.StreamUnknown
}

type streamCamouflage struct {
	got chan []byte
}

func (streamCamouflage) Datagram([]byte, net.Addr) {}
func (c streamCamouflage) Stream(conn net.Conn, consumed []byte) {
	_ = conn.Close()
	c.got <- consumed
}

// routed returns once every connection pl accepted so far is.
func (pl *publicListener) settled() {
	for range cap(pl.routing) {
		pl.routing <- struct{}{}
	}
}

// A stream connection goes, descriptor and consumed bytes, to its space's
// worker, which talks to the dialer on it, with the target connection its
// router opened (descriptor and what it read) and what the listener learned; an unauthenticated one goes whole to the listener's
// camouflage.
func TestStreamsAreHandedOver(t *testing.T) {
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = target.Close() }()
	camo := streamCamouflage{got: make(chan []byte, 4)}
	s := newTestShared(t, lineTransport{target: target.Addr().String(), camo: camo})
	pl, address := listen(t, s, "line", "127.0.0.1:0")
	a, b := randomSpace(), randomSpace()
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{
		a: {"line": {{Peer: transport.Identity{Node: transport.NodeID{1}}, Verifier: []byte("alpha")}}},
		b: {"line": {{Peer: transport.Identity{Node: transport.NodeID{2}}, Verifier: []byte("bravo")}}},
	})
	wa, wb := newFakeWorker(s, a), newFakeWorker(s, b)
	s.attach(a, wa.sockets())
	s.attach(b, wb.sockets())

	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte("bravo\nhello")); err != nil {
		t.Fatal(err)
	}
	var hs handedStream
	select {
	case hs = <-wb.streams:
	case hs = <-wa.streams:
		t.Fatal("space A's worker got space B's connection")
	case <-time.After(wait):
		t.Fatal("no handoff")
	}
	defer func() { _ = hs.conn.Close() }()
	if string(hs.consumed) != "bravo\n" || hs.listener != pl.ID || string(hs.learned) != "learned" {
		t.Fatalf("handed over listener %d with %q, learned %q", hs.listener, hs.consumed, hs.learned)
	}
	if hs.target == nil || string(hs.targetRead) != "early" {
		t.Fatalf("handed over target %v with %q read", hs.target, hs.targetRead)
	}
	defer func() { _ = hs.target.Close() }()
	far, err := target.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = far.Close() }()
	if _, err := hs.target.Write([]byte("to the target")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 13)
	_ = far.SetReadDeadline(time.Now().Add(wait))
	if _, err := io.ReadFull(far, got); err != nil || string(got) != "to the target" {
		t.Fatalf("the target read %q, %v", got, err)
	}
	// The worker reads on where the router stopped, and answers.
	buf := make([]byte, 5)
	_ = hs.conn.SetReadDeadline(time.Now().Add(wait))
	if _, err := io.ReadFull(hs.conn, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("worker read %q, %v", buf, err)
	}
	if _, err := hs.conn.Write([]byte("welcome")); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(wait))
	buf = make([]byte, 7)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "welcome" {
		t.Fatalf("dialer read %q, %v", buf, err)
	}

	probe, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Close() }()
	if _, err := probe.Write([]byte("GET / HTTP/1.1\r\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-camo.got:
		if string(got) != "GET / HTTP/1.1\r\n" {
			t.Fatalf("the camouflage got %q consumed", got)
		}
	case <-time.After(wait):
		t.Fatal("the probe never reached the camouflage")
	}
	pl.settled()
	if len(wa.streams)+len(wb.streams) != 0 {
		t.Fatal("a probe reached a worker")
	}
	if c := s.counters(b); c.Streams != 1 {
		t.Fatalf("space B: %+v", c)
	}
}

// A listener has at most so many connections in their routing work at
// once; the rest go straight to the camouflage, counted.
func TestStreamRoutingIsBounded(t *testing.T) {
	camo := streamCamouflage{got: make(chan []byte, 4)}
	s := newTestShared(t, lineTransport{camo: camo})
	s.routingLimit = 2
	_, address := listen(t, s, "line", "127.0.0.1:0")
	for range 3 { // silent: they hold their routing slots
		c, err := net.Dial("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
	}
	select {
	case got := <-camo.got:
		if len(got) != 0 {
			t.Fatalf("an overload went to the camouflage with %q consumed", got)
		}
	case <-time.After(wait):
		t.Fatal("the third connection wasn't turned away")
	}
	if li := s.counts(); li[0].StreamsOverloaded != 1 {
		t.Fatalf("listener %+v", li[0])
	}
}

// Connections waiting on their dialer's bytes don't hold routing slots:
// once RouteStream says a connection waits, its slot is free, so idle
// connections, more than the bound, don't keep a member's from being
// routed. Each idle connection is dialled once the one before waits: the
// accept loop takes a slot before the connection's routing goroutine runs,
// so connections arriving together, more than the bound, are an overload
// even if each would soon have freed its slot.
func TestIdleStreamsDontStarveRouting(t *testing.T) {
	camo := streamCamouflage{got: make(chan []byte, 8)}
	waited := make(chan struct{}, 8)
	s := newTestShared(t, lineTransport{camo: camo, waited: waited})
	s.routingLimit = 2
	_, address := listen(t, s, "line", "127.0.0.1:0")
	a := randomSpace()
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{
		a: {"line": {{Peer: transport.Identity{Node: transport.NodeID{1}}, Verifier: []byte("alpha")}}},
	})
	w := newFakeWorker(s, a)
	s.attach(a, w.sockets())
	for i := range 4 { // idle, waiting on their dialers
		c, err := net.Dial("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		select {
		case <-waited:
		case <-time.After(wait):
			t.Fatalf("idle connection %d never waited on its dialer; listener %+v", i+1, s.counts()[0])
		}
	}
	member, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = member.Close() }()
	if _, err := member.Write([]byte("alpha\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case hs := <-w.streams:
		_ = hs.conn.Close()
	case <-time.After(wait):
		t.Fatal("the member was never handed over")
	}
	if li := s.counts(); li[0].StreamsOverloaded != 0 {
		t.Fatalf("listener %+v", li[0])
	}
}

// A credential's replay history spans every listener of its transport: a datagram
// captured on one and sent to another is a replay.
func TestReplaysAcrossListeners(t *testing.T) {
	s := newTestShared(t)
	camo := &transporttest.Recorder{}
	s.camouflage = camo
	_, a := listen(t, s, udp.Name, "127.0.0.1:0")
	_, b := listen(t, s, udp.Name, "[::1]:0")
	space := randomSpace()
	p := transporttest.SymmetricPeer()
	s.setSpaces(map[transport.SpaceID]map[string][]transport.PeerLink{space: {udp.Name: {p.PeerLink}}})
	w := newFakeWorker(s, space)
	s.attach(space, w.sockets())

	capture, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = capture.Close() }()
	if err := dial(t, capture.LocalAddr().String(), p).WritePacket([]byte("once")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	_ = capture.SetReadDeadline(time.Now().Add(wait))
	n, _, err := capture.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	genuine := buf[:n]
	send := func(to string) {
		t.Helper()
		c, err := net.Dial("udp", to)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if _, err := c.Write(genuine); err != nil {
			t.Fatal(err)
		}
	}
	send(a)
	select {
	case <-w.in:
	case <-time.After(wait):
		t.Fatal("the genuine datagram on A wasn't forwarded")
	}
	send(b)
	camo.Await(t, 1)
	if c := s.counters(space); c.Replayed != 1 {
		t.Fatalf("the replay on B: %+v", c)
	}
	if w.got.Load() != 1 {
		t.Fatalf("forwarded %d, want the genuine datagram only", w.got.Load())
	}
	if remotes := (*s.routes.Load())[space].remotesForTest(); len(remotes) != 1 {
		t.Fatalf("remembered %v, want the genuine sender only", remotes)
	}
}
