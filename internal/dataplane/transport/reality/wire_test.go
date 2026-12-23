package reality

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// scriptedConn is a link's connection to a far end the test plays: it
// keeps every write, waits in one while the test holds the gate, and
// reads what the test feeds it.
type scriptedConn struct {
	net.Conn
	gate   chan struct{} // holds a token while open
	in     chan []byte
	rest   []byte
	done   chan struct{}
	writes [][]byte
}

func (c *scriptedConn) Write(p []byte) (int, error) {
	<-c.gate
	c.gate <- struct{}{}
	c.writes = append(c.writes, bytes.Clone(p))
	return len(p), nil
}

func (c *scriptedConn) Read(p []byte) (int, error) {
	if len(c.rest) == 0 {
		select {
		case c.rest = <-c.in:
		case <-c.done:
			return 0, io.EOF
		}
	}
	n := copy(p, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

func (c *scriptedConn) Close() error {
	select {
	case <-c.done:
	default:
		close(c.done)
	}
	return nil
}

func (c *scriptedConn) SetWriteDeadline(time.Time) error { return nil }
func (c *scriptedConn) LocalAddr() net.Addr              { return scriptedAddr }
func (c *scriptedConn) RemoteAddr() net.Addr             { return scriptedAddr }

var scriptedAddr = net.TCPAddrFromAddrPort(netip.MustParseAddrPort("192.0.2.1:443"))

type dialFunc func() (transport.Link, error)

func (f dialFunc) Dial(context.Context, string, transport.DialConfig) (transport.Link, error) {
	return f()
}

// wgMessage is a message of n bytes of WireGuard's type typ.
func wgMessage(typ byte, n int) []byte {
	m := make([]byte, n)
	m[0] = typ
	return m
}

// writesUnderLoad runs a path node over a link of tr, in fake time, under
// two bursts behind a blocked writer, the first in V1 frames, with
// handshakes, keepalives and a reply among the packets, and returns the
// plaintext of every record the link wrote. The link's path is fast.
func writesUnderLoad(t *testing.T, tr *Transport) (writes [][]byte) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		c := &scriptedConn{gate: make(chan struct{}, 1), in: make(chan []byte, 16), done: make(chan struct{})}
		tr.readResends = func(net.Conn) (transport.Resends, bool) { return transport.Resends{}, false }
		l := tr.newLink(c, c, transport.Shaping{}, unsentBound{}, nil)
		node, err := path.NewNode(path.NodeID{1}, path.Options{Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = node.Close() }()
		far := path.NodeID{2}
		bind := node.NewBind()
		if err := bind.SetPeers([]path.Peer{{ID: far, FirstHops: []path.NodeID{far}}}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := bind.Open(0); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = bind.Close() }()
		ep, err := bind.ParseEndpoint(hex.EncodeToString(far[:]))
		if err != nil {
			t.Fatal(err)
		}
		send := func(msgs ...[]byte) {
			t.Helper()
			for _, m := range msgs {
				if err := bind.Send([][]byte{m}, ep); err != nil {
					t.Fatal(err)
				}
			}
			synctest.Wait()
		}
		feed := func(f []byte) {
			c.in <- appendUnit(nil, f, transport.Padding{})
			synctest.Wait()
		}
		open := func() { c.gate <- struct{}{}; synctest.Wait() }
		shut := func() { <-c.gate }
		burst := func() {
			shut()
			observe(t, l, 100*mbit)
			send(wgMessage(4, 96)) // the writer waits in this one's write
			for i := range byte(60) {
				switch {
				case i%20 == 7:
					send(wgMessage(1, 148))
				case i%20 == 12:
					send(wgMessage(4, 32))
				case i%3 == 0:
					send(wgMessage(4, 112))
				default:
					send(wgMessage(4, 1392))
				}
			}
			// A probe of the far end's: a reply in the control lane.
			feed([]byte{2, 0, 1, 2, 3, 4, 5, 6, 7, 8})
			open()
		}

		open()
		dials := 0
		node.Update(path.Table{
			Links: []path.Link{{Node: far, Endpoints: []path.Endpoint{{Transport: Name, Address: "192.0.2.1:443", Dialer: dialFunc(func() (transport.Link, error) {
				if dials++; dials > 1 {
					return nil, net.ErrClosed
				}
				return l, nil
			})}}}},
			Routes: []path.Route{{Destination: far, NextHops: []path.NodeID{far}}},
		})
		synctest.Wait()
		if len(c.writes) == 0 {
			t.Fatal("the node wrote no probe on its new link")
		}
		// Its first probe answered, the link is up, in V1 frames.
		probe := c.writes[0][frameHeader:][:10]
		feed(append([]byte{3}, probe[1:]...))
		burst()
		// A probe that says the far end reads acks: frames gain seq and ack.
		feed([]byte{2, 1, 0, 0, 0, 9, 5, 6, 7, 8})
		burst()
		writes = slices.Clone(c.writes)
	})
	return writes
}

func sizesOf(writes [][]byte) (sizes []int) {
	for _, w := range writes {
		sizes = append(sizes, len(w)+recordOverhead)
	}
	return sizes
}

// TestWithCoalesceOffARecordIsOneFrame: a link whose option coalesce is
// off writes each frame as a record of its own, of the frame's size or
// MinRecord, also behind a blocked writer on a fast path,
// where one with the option on writes the same frames as full records.
func TestWithCoalesceOffARecordIsOneFrame(t *testing.T) {
	off := writesUnderLoad(t, recordPerPacket(t))
	for i, w := range off {
		size := len(w) + recordOverhead
		if frame := frameHeader + int(binary.BigEndian.Uint16(w)); packetsIn(w) != 1 || size != max(frame+recordOverhead, MinRecord) {
			t.Errorf("record %d of %d bytes carries %d packets, the first a frame of %d bytes", i, size, packetsIn(w), frame)
		}
	}
	on := writesUnderLoad(t, newTransport(Options{}))
	full := 0
	for _, n := range sizesOf(on) {
		if n == maxUnit {
			full++
		}
	}
	// Two bursts of about 57 kB.
	if full != 6 || len(on) > 30 {
		t.Errorf("coalescing: %d records, %d full, want at most 30 and 6; their sizes:\n%v", len(on), full, sizesOf(on))
	}
	if n := len(off); n < 120 {
		t.Errorf("%d records with the option off, want one for each of the script's 120 packets and more", n)
	}
}

// farEnd is a connection to a far end that costs next to nothing: it
// counts the packets in what it is written, whatever the records, and
// answers probes.
type farEnd struct {
	scriptedConn
	head    []byte // of a frame: its header and first byte
	body    int    // left of it
	packets int
	want    atomic.Int64
	reached chan struct{} // gets one when packets comes to want
}

func newFarEnd() *farEnd {
	return &farEnd{scriptedConn: scriptedConn{in: make(chan []byte, 16), done: make(chan struct{})}, reached: make(chan struct{}, 1)}
}

func (c *farEnd) Write(p []byte) (int, error) {
	for q := p; len(q) > 0; {
		if c.body > 0 {
			n := min(c.body, len(q))
			c.body -= n
			q = q[n:]
			continue
		}
		c.head = append(c.head, q[0])
		q = q[1:]
		if len(c.head) <= frameHeader {
			continue
		}
		c.body = int(c.head[0]&0x3f)<<8 + int(c.head[1]) - 1
		kind := c.head[frameHeader]
		c.head = c.head[:0]
		switch kind {
		case 2: // a probe, whole in its record
			c.in <- appendUnit(nil, append([]byte{3}, q[:9]...), transport.Padding{})
		case 1, 6:
			if c.packets++; int64(c.packets) == c.want.Load() {
				c.reached <- struct{}{}
			}
		}
	}
	return len(p), nil
}

// benchmarkWriter is a node's writer sending bursts of 64 full packets
// over a link of tr to a connection that costs nothing, from WireGuard's
// Bind down.
func benchmarkWriter(b *testing.B, tr *Transport, before func(*link)) {
	const packets = 64
	c := newFarEnd()
	tr.readResends = func(net.Conn) (transport.Resends, bool) { return transport.Resends{}, false }
	l := tr.newLink(c, c, transport.Shaping{}, unsentBound{}, nil)
	links := make(chan struct{}, 1)
	node, err := path.NewNode(path.NodeID{1}, path.Options{Log: slog.New(slog.DiscardHandler), OnLinks: func() {
		select {
		case links <- struct{}{}:
		default:
		}
	}})
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = node.Close() }()
	far := path.NodeID{2}
	dialed := false
	node.Update(path.Table{
		Links: []path.Link{{Node: far, Endpoints: []path.Endpoint{{Transport: Name, Address: "192.0.2.1:443", Dialer: dialFunc(func() (transport.Link, error) {
			if dialed {
				return nil, net.ErrClosed
			}
			dialed = true
			return l, nil
		})}}}},
		Routes: []path.Route{{Destination: far, NextHops: []path.NodeID{far}}},
	})
	for len(node.Neighbors()) == 0 || !node.Neighbors()[0].Up {
		<-links
	}
	bind := node.NewBind()
	if err := bind.SetPeers([]path.Peer{{ID: far, FirstHops: []path.NodeID{far}}}); err != nil {
		b.Fatal(err)
	}
	ep, err := bind.ParseEndpoint(hex.EncodeToString(far[:]))
	if err != nil {
		b.Fatal(err)
	}
	// V1 frames, of 1430 bytes with reality's headers.
	bufs := make([][]byte, packets)
	for i := range bufs {
		bufs[i] = wgMessage(4, 1410)
	}
	b.SetBytes(packets * (frameHeader + 18 + 1410))
	b.ReportAllocs()
	for b.Loop() {
		if before != nil {
			before(l)
		}
		c.want.Add(packets)
		if err := bind.Send(bufs, ep); err != nil {
			b.Fatal(err)
		}
		<-c.reached
	}
}

func BenchmarkWriter(b *testing.B) { benchmarkWriter(b, recordPerPacket(b), nil) }
