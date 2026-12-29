//go:build !windows

package ipstack

import (
	"io"
	"net"
	"net/netip"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
)

// end is one of a connection in a bubble; "EOF" is the other side's end of sending.
type end struct{ net.Conn }

func (e end) CloseWrite() error { return nil }

func (e end) Read(b []byte) (int, error) {
	n, err := e.Conn.Read(b)
	if string(b[:n]) == "EOF" {
		return 0, io.EOF
	}
	return n, err
}

// A connection waits for as long as both ends have it open, asleep or not. With one end
// closed it ends some time after the last byte: an app that has gone says nothing more.
func TestHowLongAConnectionWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app, near := net.Pipe()
		far, server := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			never, nothing := func(int) bool { return false }, func(int) {}
			up, down := lane{end{near}, end{far}, 4096, never, nothing}, lane{end{far}, end{near}, 4096, never, nothing}
			pass(up, down, func() { _ = near.Close(); _ = far.Close() })
		}()
		go func() { _, _ = io.Copy(io.Discard, app) }()
		say := func(c net.Conn, what string) {
			t.Helper()
			if _, err := c.Write([]byte(what)); err != nil {
				t.Fatalf("%q: %v", what, err)
			}
		}
		bubble.Pass(100 * time.Hour)
		say(app, "EOF")
		for range 3 {
			bubble.Pass(oneSided - time.Second)
			say(server, "a part of the answer")
		}
		bubble.Pass(oneSided)
		<-done
		_ = app.Close()
	})
}

func TestAnUnusedSocketEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close(); _ = w.Close() }()
		s, at := &socket{conn: &conn{File: r}, used: time.Now()}, port{protocol: packet.UDP, AddrPort: netip.MustParseAddrPort("100.64.0.7:40000")}
		f := &Forwarder{sockets: map[port]*socket{at: s}}
		bubble.Pass(UnusedFor - 1)
		if !f.waits(at, s) {
			t.Error("it ended too early")
		}
		bubble.Pass(1)
		if f.waits(at, s) || len(f.sockets) != 0 {
			t.Error("it is still there")
		}
	})
}
