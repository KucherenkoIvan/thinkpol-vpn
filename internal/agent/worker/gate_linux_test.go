//go:build linux && !android

package worker

import (
	"bytes"
	"net"
	"net/netip"
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
)

// gateSide is a gateLink's far ends, as a gate taken over holds them: raw.
type gateSide struct{ data, control *os.File }

func connected(t *testing.T, g *gateLink, shared *sharedListeners, counters chan ipc.SharedCounters) gateSide {
	t.Helper()
	data, err := ipc.NewPair()
	if err != nil {
		t.Fatal(err)
	}
	control, err := ipc.NewPair()
	if err != nil {
		t.Fatal(err)
	}
	if err := g.connect(ipc.Message{Files: []*os.File{data[1], control[1]}}, shared, counters); err != nil {
		t.Fatal(err)
	}
	return gateSide{data[0], control[0]}
}

func send(t *testing.T, f *os.File, kind ipc.Kind, payload []byte, files ...*os.File) {
	t.Helper()
	var oob []byte
	if len(files) > 0 {
		fds := make([]int, len(files))
		for i, f := range files {
			fds[i] = int(f.Fd())
		}
		oob = unix.UnixRights(fds...)
	}
	if err := unix.Sendmsg(int(f.Fd()), append([]byte{byte(kind)}, payload...), oob, nil, 0); err != nil {
		t.Fatal(err)
	}
}

func tcpFile(t *testing.T) *os.File {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	f, err := c.(*net.TCPConn).File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// A gate that is taken over can send a worker anything. What is wrong is lost, and what
// is right still comes after it; the same goes for the next gate.
func TestGarbageFromTheGateIsLostAlone(t *testing.T) {
	g := &gateLink{}
	defer g.close()
	shared := newSharedListeners(g)
	ls := shared.update([]ipc.Listener{{ID: 1, Transport: "udp", Address: "192.0.2.1:443"}, {ID: 2, Transport: "reality", Stream: true, Address: "192.0.2.1:443"}})
	counters := make(chan ipc.SharedCounters, 1)
	for range 2 {
		gate := connected(t, g, shared, counters)
		pipe, other, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stream := func(listener uint32, files ...*os.File) ipc.Message {
			m := ipc.StreamMessage(ipc.Stream{Listener: listener, Consumed: []byte("hello")}, files[0], nil)
			m.Files = files
			return m
		}
		for _, m := range []ipc.Message{
			{Kind: ipc.KindStop}, {Kind: 200, Payload: []byte("no such kind")}, {Kind: ipc.KindCounters, Payload: []byte("{")},
			{Kind: ipc.KindStream}, {Kind: ipc.KindStream, Payload: bytes.Repeat([]byte{0xff}, 40), Files: []*os.File{tcpFile(t)}},
			stream(2, pipe), stream(2, tcpFile(t), other), stream(9, tcpFile(t)), stream(1, tcpFile(t)),
			{Kind: ipc.KindGate, Files: []*os.File{pipe, other}},
		} {
			send(t, gate.control, m.Kind, m.Payload, m.Files...)
			send(t, gate.data, m.Kind, m.Payload, m.Files...)
		}
		send(t, gate.data, ipc.KindDatagrams, []byte("half a header"))

		send(t, gate.control, ipc.KindStream, stream(2, tcpFile(t)).Payload, tcpFile(t))
		if st := <-ls[1].streams; string(st.Consumed) != "hello" {
			t.Fatalf("handed over %q", st.Consumed)
		}
		m, err := ipc.CountersMessage(ipc.SharedCounters{Forwarded: 7})
		if err != nil {
			t.Fatal(err)
		}
		send(t, gate.control, m.Kind, m.Payload)
		if c := <-counters; c.Forwarded != 7 {
			t.Fatalf("counters %+v", c)
		}
		var ds ipc.Datagrams
		ds.Add(ipc.DatagramHeader{Listener: 1, Remote: netip.MustParseAddrPort("192.0.2.9:9")}, []byte("a datagram"))
		send(t, gate.data, ipc.KindDatagrams, ds.Payload())
		if got, err := ls[0].packets.ReadBatch(); err != nil || string(got[0].B) != "a datagram" {
			t.Fatalf("got %v, %v", got, err)
		}
		for _, f := range []*os.File{gate.data, gate.control, pipe, other} {
			_ = f.Close()
		}
	}
}
