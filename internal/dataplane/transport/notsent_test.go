package transport_test

import (
	"net"
	"runtime"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// TestTCPNotSentLowatReadsBack: on Linux and macOS a loopback TCP
// connection's two ends read back the bound set on each, and zero leaves
// the kernel's own; a connection that isn't a socket sets and reads
// nothing.
func TestTCPNotSentLowatReadsBack(t *testing.T) {
	p, q := net.Pipe()
	defer func() { _ = p.Close(); _ = q.Close() }()
	if err := transport.SetTCPNotSentLowat(p, 16384); err != nil {
		t.Fatalf("a pipe: %v", err)
	}
	if _, ok := transport.TCPNotSentLowat(p); ok {
		t.Fatal("a pipe read a TCP_NOTSENT_LOWAT")
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no TCP_NOTSENT_LOWAT on " + runtime.GOOS)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	dialled, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dialled.Close() }()
	acc, ok := <-accepted
	if !ok {
		t.Fatal("accept failed")
	}
	defer func() { _ = acc.Close() }()

	before, ok := transport.TCPNotSentLowat(acc)
	if !ok {
		t.Fatal("the accepted end read no TCP_NOTSENT_LOWAT")
	}
	if err := transport.SetTCPNotSentLowat(acc, 0); err != nil {
		t.Fatal(err)
	}
	if n, _ := transport.TCPNotSentLowat(acc); n != before {
		t.Fatalf("zero changed TCP_NOTSENT_LOWAT from %d to %d", before, n)
	}
	for _, c := range []struct {
		name string
		conn net.Conn
		n    int
	}{{"dialled", dialled, 16384}, {"accepted", acc, 131072}} {
		if err := transport.SetTCPNotSentLowat(c.conn, c.n); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if n, ok := transport.TCPNotSentLowat(c.conn); !ok || n != c.n {
			t.Errorf("%s end reads TCP_NOTSENT_LOWAT %d (%v), want %d", c.name, n, ok, c.n)
		}
	}
}

// TestNotSentForIsAQuarterOfTheProduct: the bound is a quarter of the
// bandwidth-delay product the path layer measured, within 16 KiB–4 MiB,
// the floor until rate and round trip are both measured; once set it
// moves only by a step (to 2/3 or 3/2 of itself, or past).
func TestNotSentForIsAQuarterOfTheProduct(t *testing.T) {
	const ms = time.Millisecond
	mbit := func(r float64) uint64 { return uint64(r * 1e6 / 8) }
	for _, c := range []struct {
		name string
		cur  int
		v    transport.PathView
		want int
	}{
		{"nothing measured", 0, transport.PathView{}, transport.NotSentAutoMin},
		{"no round trip yet", 0, transport.PathView{SendRate: mbit(100)}, transport.NotSentAutoMin},
		{"no rate yet", 0, transport.PathView{MinRTT: 100 * ms}, transport.NotSentAutoMin},
		{"2 Mbit/s at 100 ms: the floor", 0, transport.PathView{SendRate: mbit(2), MinRTT: 100 * ms}, transport.NotSentAutoMin},
		{"20 Mbit/s at 100 ms", 0, transport.PathView{SendRate: mbit(20), MinRTT: 100 * ms}, 62500},
		{"100 Mbit/s at 100 ms", 0, transport.PathView{SendRate: mbit(100), MinRTT: 100 * ms}, 312500},
		{"1 Gbit/s at 1 ms", 0, transport.PathView{SendRate: mbit(1000), MinRTT: ms}, 31250},
		{"100 Mbit/s at 1 ms: the floor", 0, transport.PathView{SendRate: mbit(100), MinRTT: ms}, transport.NotSentAutoMin},
		{"1 Gbit/s at 300 ms: the ceiling", 0, transport.PathView{SendRate: mbit(1000), MinRTT: 300 * ms}, transport.NotSentAutoMax},
		{"within a step up: kept", 100000, transport.PathView{SendRate: 1_000_000, MinRTT: 590 * ms}, 100000},
		{"a step up", 100000, transport.PathView{SendRate: 1_000_000, MinRTT: 600 * ms}, 150000},
		{"within a step down: kept", 150000, transport.PathView{SendRate: 1_000_000, MinRTT: 401 * ms}, 150000},
		{"a step down", 150000, transport.PathView{SendRate: 1_000_000, MinRTT: 400 * ms}, 100000},
		{"back to the floor once the rate is gone", 312500, transport.PathView{MinRTT: 100 * ms}, transport.NotSentAutoMin},
		{"at the floor, a little more kept", transport.NotSentAutoMin, transport.PathView{SendRate: mbit(3), MinRTT: 100 * ms}, transport.NotSentAutoMin},
	} {
		if got := transport.NotSentFor(c.cur, c.v); got != c.want {
			t.Errorf("%s: NotSentFor(%d, %+v) = %d, want %d", c.name, c.cur, c.v, got, c.want)
		}
	}
}
