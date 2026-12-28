package path

import (
	"bytes"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// fakeLink is a transport link whose far end can move.
type fakeLink struct {
	mu     sync.Mutex
	remote net.Addr
	done   chan struct{}
	once   sync.Once
}

func (f *fakeLink) ReadPacket([]byte) (int, error) { <-f.done; return 0, net.ErrClosed }
func (f *fakeLink) WritePacket([]byte) error       { return nil }
func (f *fakeLink) Close() error                   { f.once.Do(func() { close(f.done) }); return nil }
func (f *fakeLink) Health() transport.Report       { return transport.Report{} }
func (f *fakeLink) Diag() map[string]string        { return nil }
func (f *fakeLink) LocalAddr() net.Addr {
	return net.UDPAddrFromAddrPort(netip.MustParseAddrPort("192.0.2.10:4500"))
}
func (f *fakeLink) RemoteAddr() net.Addr {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.remote
}

// A listener's link following its dialer to a new address (a NAT rebind)
// is logged at info level, the addresses by their tags only.
func TestARemoteThatMovesIsLoggedByItsTag(t *testing.T) {
	// The node's watcher stays out of the way: no time passes in the bubble.
	inBubble(t, func(t *testing.T) {
		var out bytes.Buffer
		n, err := NewNode(NodeID{1}, Options{Log: slog.New(slog.NewTextHandler(&out, nil))})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = n.Close() })
		before := net.UDPAddrFromAddrPort(netip.MustParseAddrPort("198.51.100.20:61000"))
		after := net.UDPAddrFromAddrPort(netip.MustParseAddrPort("198.51.100.20:61999"))
		tl := &fakeLink{remote: before, done: make(chan struct{})}
		l := n.addLink(transport.Identity{Node: NodeID{2}}, tl, false, "udp", -1, transport.Shaping{})
		l.watchRemote()
		if strings.Contains(out.String(), "moved") {
			t.Fatalf("logged a move that didn't happen:\n%s", out.String())
		}
		tl.mu.Lock()
		tl.remote = after
		tl.mu.Unlock()
		l.watchRemote()
		line := out.String()
		want := []string{`msg="link remote moved"`, "local_port=4500", "remote=" + remoteTag(after.String()), "previous=" + remoteTag(before.String())}
		for _, w := range want {
			if !strings.Contains(line, w) {
				t.Errorf("log lacks %s:\n%s", w, line)
			}
		}
		if strings.Contains(line, "198.51.100.20") || strings.Contains(line, "61999") {
			t.Errorf("log quotes the address:\n%s", line)
		}
	})
}
