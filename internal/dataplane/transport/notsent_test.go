package transport_test

import (
	"net"
	"runtime"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// TestTCPNotSentLowatReadsBack: on Linux and macOS a loopback TCP
// connection's two ends read back the bound set on each, and zero leaves
// the kernel's own; a connection that isn't a socket sets and reads
// nothing, and says it set nothing.
func TestTCPNotSentLowatReadsBack(t *testing.T) {
	p, q := net.Pipe()
	defer func() { _ = p.Close(); _ = q.Close() }()
	if set, err := transport.SetTCPNotSentLowat(p, 16384); set || err != nil {
		t.Fatalf("a pipe: set %v, %v; want nothing set and no error", set, err)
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
	if set, err := transport.SetTCPNotSentLowat(acc, 0); set || err != nil {
		t.Fatalf("zero: set %v, %v; want nothing set", set, err)
	}
	if n, _ := transport.TCPNotSentLowat(acc); n != before {
		t.Fatalf("zero changed TCP_NOTSENT_LOWAT from %d to %d", before, n)
	}
	for _, c := range []struct {
		name string
		conn net.Conn
		n    int
	}{{"dialled", dialled, 16384}, {"accepted", acc, 131072}} {
		if set, err := transport.SetTCPNotSentLowat(c.conn, c.n); !set || err != nil {
			t.Fatalf("%s: set %v, %v", c.name, set, err)
		}
		if n, ok := transport.TCPNotSentLowat(c.conn); !ok || n != c.n {
			t.Errorf("%s end reads TCP_NOTSENT_LOWAT %d (%v), want %d", c.name, n, ok, c.n)
		}
	}
}
