package worker

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

type sentDatagram struct {
	h ipc.DatagramHeader
	d string
}

type recordingSender struct {
	mu       sync.Mutex
	messages int
	sent     []sentDatagram
}

func (r *recordingSender) SendDatagrams(m *ipc.Datagrams) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages++
	return ipc.EachRun(m.Payload(), func(h ipc.DatagramHeader, ds [][]byte) {
		for _, d := range ds {
			r.sent = append(r.sent, sentDatagram{h, string(d)})
		}
	})
}

type queued struct {
	listener uint32
	from, d  string
}

func message(ds ...queued) []byte {
	var m ipc.Datagrams
	for _, d := range ds {
		m.Add(ipc.DatagramHeader{Listener: d.listener, Remote: netip.MustParseAddrPort(d.from)}, []byte(d.d))
	}
	return m.Payload()
}

func readBatch(t *testing.T, fc *forwardedConn) (got []string) {
	t.Helper()
	ds, err := fc.ReadBatch()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		got = append(got, d.From.String()+" "+string(d.B))
	}
	return got
}

func TestForwardedDatagramsReachTheirListener(t *testing.T) {
	send := &recordingSender{}
	s := newSharedListeners(send)
	ls := s.update([]ipc.Listener{{ID: 1, Transport: "udp", Address: "192.0.2.1:443"}, {ID: 2, Transport: "udp", Address: "[2001:db8::1]:443"}})
	if len(ls) != 2 || ls[0].packets == nil || ls[1].packets == nil || ls[0].streams != nil {
		t.Fatalf("listeners %+v", ls)
	}
	if got := ls[0].packets.LocalAddr().String(); got != "192.0.2.1:443" {
		t.Errorf("local address %s", got)
	}
	if err := s.datagrams(message(
		queued{2, "[2001:db8::9]:5000", "to two"},
		queued{1, "198.51.100.7:4000", "to one"}, queued{9, "198.51.100.7:4000", "to nobody"},
		queued{1, "198.51.100.8:4000", "another client"}, queued{1, "198.51.100.7:4000", "to one again"},
	)); err != nil {
		t.Fatal(err)
	}
	if err := s.datagrams([]byte{1, 2}); err == nil {
		t.Fatal("a malformed datagram message was taken")
	}
	if got, want := readBatch(t, ls[0].packets), []string{"198.51.100.7:4000 to one", "198.51.100.8:4000 another client", "198.51.100.7:4000 to one again"}; !slices.Equal(got, want) {
		t.Fatalf("listener 1 read %q, want %q", got, want)
	}
	if got, want := readBatch(t, ls[1].packets), []string{"[2001:db8::9]:5000 to two"}; !slices.Equal(got, want) {
		t.Fatalf("listener 2 read %q, want %q", got, want)
	}
	from := net.UDPAddrFromAddrPort(netip.MustParseAddrPort("[2001:db8::9]:5000"))
	if err := ls[0].packets.WriteBatch([][]byte{[]byte("reply")}, from); err != nil {
		t.Fatal(err)
	}
	want := sentDatagram{ipc.DatagramHeader{Listener: 1, Remote: netip.MustParseAddrPort("[2001:db8::9]:5000")}, "reply"}
	if len(send.sent) != 1 || send.sent[0] != want {
		t.Fatalf("sent %+v, want %+v", send.sent, want)
	}

	// Listener 1 stays the same; listener 2 goes.
	again := s.update([]ipc.Listener{{ID: 1, Transport: "udp", Address: "192.0.2.1:443"}})
	if len(again) != 1 || again[0].packets != ls[0].packets {
		t.Fatalf("a listener that stayed changed: %+v", again)
	}
	select {
	case <-ls[1].Done:
	default:
		t.Fatal("a listener that went isn't done")
	}
	if _, err := ls[1].packets.ReadBatch(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("reading a listener that went: %v", err)
	}
	_ = ls[0].packets.Close()
	if err := ls[0].packets.WriteBatch([][]byte{[]byte("x")}, from); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("writing a closed conn: %v", err)
	}
}

func TestRepliesOverOneMessageAllGo(t *testing.T) {
	send := &recordingSender{}
	ls := newSharedListeners(send).update([]ipc.Listener{{ID: 1, Transport: "udp", Address: "192.0.2.1:443"}})
	var ds [][]byte
	for i := range 64 {
		ds = append(ds, bytes.Repeat([]byte{byte(i)}, 2000))
	}
	if err := ls[0].packets.WriteBatch(ds, net.UDPAddrFromAddrPort(netip.MustParseAddrPort("192.0.2.9:9"))); err != nil {
		t.Fatal(err)
	}
	if len(send.sent) != len(ds) || send.messages != 2 {
		t.Fatalf("%d datagrams in %d messages", len(send.sent), send.messages)
	}
	for i, d := range send.sent {
		if d.d != string(ds[i]) {
			t.Fatalf("datagram %d isn't the one written", i)
		}
	}
}

func TestAFullQueueDrops(t *testing.T) {
	s := newSharedListeners(&recordingSender{})
	s.update([]ipc.Listener{{ID: 1, Transport: "udp", Address: "192.0.2.1:443"}})
	for range forwardedQueue + 10 {
		if err := s.datagrams(message(queued{1, "198.51.100.7:4000", "x"})); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.drops(); got != (SharedDrops{QueueFull: 10}) {
		t.Fatalf("drops %+v, want 10 for a full queue", got)
	}
}

func TestHandedStreams(t *testing.T) {
	s := newSharedListeners(&recordingSender{})
	ls := s.update([]ipc.Listener{{ID: 3, Transport: "reality", Stream: true, Address: "192.0.2.1:443", Handoff: []byte("settings")}, {ID: 4, Transport: "udp", Address: "192.0.2.1:443"}})
	if string(ls[0].Handoff) != "settings" {
		t.Fatalf("handoff settings %q", ls[0].Handoff)
	}
	mine, theirs := net.Pipe()
	defer func() { _ = theirs.Close() }()
	target, far := net.Pipe()
	defer func() { _ = far.Close() }()
	s.stream(3, transport.StreamHandoff{Conn: mine, Consumed: []byte("hello"), Target: target, TargetRead: []byte("early")})
	select {
	case st := <-ls[0].streams:
		if st.Conn != mine || string(st.Consumed) != "hello" || st.Target != target || string(st.TargetRead) != "early" {
			t.Fatalf("got %+v", st)
		}
	default:
		t.Fatal("no stream")
	}
	// To a datagram listener or an unknown one: closed, its target too.
	for _, id := range []uint32{4, 99} {
		a, b := net.Pipe()
		c, d := net.Pipe()
		s.stream(id, transport.StreamHandoff{Conn: a, Target: c})
		for _, far := range []net.Conn{b, d} {
			_ = far.SetReadDeadline(time.Now().Add(time.Second))
			if _, err := far.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("listener %d: a connection stayed open (%v)", id, err)
			}
			_ = far.Close()
		}
	}
}

func TestListenServesTheTransport(t *testing.T) {
	reg, err := transport.NewRegistry(udp.New(udp.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	s := newSharedListeners(&recordingSender{})
	ls := s.update([]ipc.Listener{
		{ID: 1, Transport: "udp", Address: "192.0.2.1:443"},
		{ID: 2, Transport: "udp", Stream: true, Address: "192.0.2.1:443"},
		{ID: 3, Transport: "tls", Address: "192.0.2.1:443"},
	})
	l, err := ls[0].Listen(reg, transport.Admission{Peers: transport.NewPeerTable()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if _, ok := l.(*udp.Listener); !ok || l.Addr().String() != "192.0.2.1:443" {
		t.Fatalf("listened with a %T on %v", l, l.Addr())
	}
	for _, bad := range ls[1:] {
		if _, err := bad.Listen(reg, transport.Admission{}); err == nil {
			t.Errorf("listener %d (%s, stream %v) listened", bad.ID, bad.Transport, bad.Stream)
		}
	}
	_ = s.datagrams(message(queued{9, "198.51.100.7:4000", "x"}))
	a, b := net.Pipe()
	defer func() { _ = b.Close() }()
	s.stream(1, transport.StreamHandoff{Conn: a})
	if got := s.drops(); got != (SharedDrops{UnknownListener: 2}) {
		t.Fatalf("drops %+v, want 2 for unknown listeners", got)
	}
}
