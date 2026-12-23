package transport_test

import (
	"io"
	"net"
	"runtime"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// TestTCPResendsCountWhatWasSent: on Linux, macOS and Windows a loopback TCP
// connection that sent 256 KiB reads at least that many bytes sent, and
// fewer resent than sent; a connection that isn't TCP reads nothing.
func TestTCPResendsCountWhatWasSent(t *testing.T) {
	if !slices.Contains([]string{"linux", "darwin", "windows"}, runtime.GOOS) {
		if _, ok := transport.TCPResends(nil); ok {
			t.Fatal("resend counters on a system that gives none")
		}
		t.Skip("no TCP send counters read on " + runtime.GOOS)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	const size = 256 << 10
	done := make(chan error, 1) // the far end read all size bytes
	go func() {
		c, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = c.Close() }()
		_, err = io.CopyN(io.Discard, c, size)
		done <- err
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s, ok := transport.TCPResends(c)
	if !ok || s.Sent < size || s.Resent > s.Sent {
		t.Fatalf("resend counters %+v, %t after %d bytes; want at least that many sent", s, ok, size)
	}
	a, b := net.Pipe()
	defer func() { _, _ = a.Close(), b.Close() }()
	if s, ok := transport.TCPResends(a); ok {
		t.Fatalf("resend counters %+v of a pipe", s)
	}
}
