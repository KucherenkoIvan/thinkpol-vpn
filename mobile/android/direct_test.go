package android

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
)

var own6 = netip.MustParseAddr("fd00::7")

// app is the phone's side: a TCP/IP stack whose packets d gets, as the TUN's reader does it.
type app struct {
	*ipStack
	t      *testing.T
	d      *direct
	sites  siteFlows
	engine chan []byte    // what d leaves to the engine
	tunnel func(p []byte) // instead of engine, for a site
}

func newApp(t *testing.T, direct ...string) *app {
	t.Helper()
	a := &app{t: t, engine: make(chan []byte, 1000)}
	var err error
	a.ipStack, err = newStack(func(p []byte) {
		_, dst, _ := addresses(p)
		if !dns.IsSite(dst) && a.d.take(p) { // here, for the tests' far ends are at the loopback address
			return
		}
		switch _, site, ok := a.sites.route(a.d, p); {
		case ok && site && a.tunnel != nil:
			a.tunnel(p)
		case ok:
			a.engine <- bytes.Clone(p)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if a.d, err = newDirect(ways{set: set(t, direct...)}, &dns.Sites{}, a.take); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.d.close(); a.s.Destroy() })
	return a
}

func (a *app) connect(t *testing.T, to netip.AddrPort) (net.Conn, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	from := own4
	if to.Addr().Is6() {
		from = own6
	}
	c, err := a.dial(ctx, "tcp", from, to)
	if err == nil {
		t.Cleanup(func() { _ = c.Close() })
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	}
	return c, err
}

// farEnd listens, and has what connected.
func farEnd(t *testing.T, at string) (netip.AddrPort, <-chan *net.TCPConn) {
	t.Helper()
	l, err := net.Listen("tcp", at)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan *net.TCPConn, 10)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			got <- c.(*net.TCPConn)
		}
	}()
	t.Cleanup(func() { _ = l.Close() })
	return l.Addr().(*net.TCPAddr).AddrPort(), got
}

// ends are both of a connection that goes direct.
func ends(t *testing.T, a *app, at string) (net.Conn, *net.TCPConn) {
	t.Helper()
	to, got := farEnd(t, at)
	near, err := a.connect(t, to)
	if err != nil {
		t.Fatal(err)
	}
	far := <-got
	t.Cleanup(func() { _ = far.Close() })
	return near, far
}

func TestADirectConnection(t *testing.T) {
	for _, at := range []string{"127.0.0.1:0", "[::1]:0"} {
		near, far := ends(t, newApp(t, "127.0.0.0/8", "::1/128"), at)
		sent := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
		for what, pair := range map[string][2]net.Conn{"up": {near, far}, "down": {far, near}} {
			go func() {
				_, _ = pair[0].Write(sent)
				_ = pair[0].(halfCloser).CloseWrite() // the other half goes on
			}()
			if got, err := io.ReadAll(pair[1]); err != nil || !bytes.Equal(got, sent) {
				t.Errorf("%s %s: %d bytes of %d, %v", at, what, len(got), len(sent), err)
			}
		}
	}
}

// Browsers choose between IPv6 and IPv4 by which answers first, or fails.
func TestAnAppHearsWhatTheFarEndSays(t *testing.T) {
	a := newApp(t, "127.0.0.0/8")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	to := l.Addr().(*net.TCPAddr).AddrPort()
	_ = l.Close()
	if _, err := a.connect(t, to); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("nobody listens: %v", err)
	}
	near, far := ends(t, a, "127.0.0.1:0")
	_ = far.SetLinger(0)
	_ = far.Close()
	if _, err := near.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("the far end reset: %v", err)
	}
	_, far = ends(t, a, "127.0.0.1:0")
	for _, e := range a.s.RegisteredEndpoints() {
		e.Abort()
	}
	if _, err := far.Read(make([]byte, 1)); !errors.Is(err, unix.ECONNRESET) {
		t.Errorf("the app reset: %v", err)
	}
}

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
			pass(end{near}, end{far}, func() { _ = near.Close(); _ = far.Close() })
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

// echo answers each datagram with itself and what it is given.
func echo(t *testing.T, at string, more []byte) (netip.AddrPort, <-chan netip.AddrPort) {
	t.Helper()
	c, err := net.ListenPacket("udp", at)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	from := make(chan netip.AddrPort, 2*maxSockets)
	go func() {
		b := make([]byte, 2000)
		for {
			n, a, err := c.ReadFrom(b)
			if err != nil {
				return
			}
			from <- a.(*net.UDPAddr).AddrPort()
			_, _ = c.WriteTo(append(b[:n:n], more...), a)
		}
	}()
	return c.LocalAddr().(*net.UDPAddr).AddrPort(), from
}

func (a *app) port(t *testing.T, at netip.AddrPort) net.PacketConn {
	t.Helper()
	c, err := a.listenPacket(at)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	return c
}

func ask(t *testing.T, c net.PacketConn, to netip.AddrPort) []byte {
	t.Helper()
	if _, err := c.WriteTo([]byte("who"), net.UDPAddrFromAddrPort(to)); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 5000)
	n, from, err := c.ReadFrom(b)
	if err != nil {
		t.Fatalf("%v: %v", to, err)
	}
	if from.(*net.UDPAddr).AddrPort() != to {
		t.Errorf("%v has answered for %v", from, to)
	}
	return b[:n]
}

func TestDirectDatagrams(t *testing.T) {
	a := newApp(t, "127.0.0.0/8", "::1/128")
	more := bytes.Repeat([]byte{7}, 2*MTU) // an answer comes whole, larger than the MTU too
	for at, own := range map[string]netip.Addr{"127.0.0.1:0": own4, "[::1]:0": own6} {
		one, seenByOne := echo(t, at, more)
		two, seenByTwo := echo(t, at, nil)
		c := a.port(t, netip.AddrPortFrom(own, 40000))
		if got := ask(t, c, one); !bytes.Equal(got, append([]byte("who"), more...)) {
			t.Errorf("%s: an answer of %d bytes", at, len(got))
		}
		if got := ask(t, c, two); string(got) != "who" {
			t.Errorf("%s: %q", at, got)
		}
		if x, y := <-seenByOne, <-seenByTwo; x != y {
			t.Errorf("one port of an app is %v to one and %v to another", x, y)
		}
	}
}

// With as many as there may be, a new one works and the longest unused goes.
func TestTheNumberOfDirectConnections(t *testing.T) {
	a := newApp(t, "127.0.0.0/8")
	silent, err := net.ListenPacket("udp", "127.0.0.1:0") // an answer counts as use, and may be late
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	for i := range uint16(maxSockets + 1) {
		a.d.take(packettest.UDPDatagram(netip.AddrPortFrom(own4, 40000+i), silent.LocalAddr().(*net.UDPAddr).AddrPort(), nil))
	}
	a.d.mu.Lock()
	n, first, last := len(a.d.sockets), a.d.sockets[port{protocol: udpProtocol, AddrPort: netip.AddrPortFrom(own4, 40000)}], a.d.sockets[port{protocol: udpProtocol, AddrPort: netip.AddrPortFrom(own4, 40000+maxSockets)}]
	a.d.mu.Unlock()
	if n != maxSockets || first != nil || last == nil {
		t.Errorf("%d sockets, the first is %v, the last %v", n, first, last)
	}

	at, _ := farEnd(t, "127.0.0.1:0")
	a.d.mu.Lock()
	for range maxConnections {
		a.d.open[&connection{end: func() {}}] = struct{}{}
	}
	a.d.mu.Unlock()
	if _, err := a.connect(t, at); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("one connection more: %v", err)
	}
}

func TestAnUnusedSocketEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close(); _ = w.Close() }()
		s, at := &socket{File: r, used: time.Now()}, port{protocol: udpProtocol, AddrPort: netip.AddrPortFrom(own4, 40000)}
		o := &direct{sockets: map[port]*socket{at: s}}
		bubble.Pass(unusedFor - 1)
		if !o.waits(at, s) {
			t.Error("it ended too early")
		}
		bubble.Pass(1)
		if o.waits(at, s) || len(o.sockets) != 0 {
			t.Error("it is still there")
		}
	})
}

// What goes direct no more ends at once, and what an app sends on is the engine's.
func TestTheRulesChange(t *testing.T) {
	a := newApp(t, "127.0.0.0/8", "::1/128")
	near, far := ends(t, a, "127.0.0.1:0")
	stays, staysFar := ends(t, a, "[::1]:0")
	to, _ := echo(t, "127.0.0.1:0", nil)
	c := a.port(t, netip.AddrPortFrom(own4, 40000))
	ask(t, c, to)

	a.d.change(ways{set: set(t, "::1/128")})
	if _, err := far.Read(make([]byte, 1)); !errors.Is(err, unix.ECONNRESET) {
		t.Errorf("the far end hears %v", err)
	}
	if _, err := near.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("the app hears %v", err)
	}
	if _, err := stays.Write([]byte("x")); err != nil {
		t.Error(err)
	}
	if _, err := staysFar.Read(make([]byte, 1)); err != nil {
		t.Errorf("a connection that still goes direct: %v", err)
	}
	for len(a.engine) > 0 {
		<-a.engine
	}
	if _, err := c.WriteTo([]byte("who"), net.UDPAddrFromAddrPort(to)); err != nil {
		t.Fatal(err)
	}
	if _, dst, _ := addresses(<-a.engine); dst != to.Addr() {
		t.Errorf("the engine got a packet to %v", dst)
	}

	a.d.change(ways{set: set(t, "127.0.0.0/8")})
	ends(t, a, "127.0.0.1:0")
	ask(t, c, to)
}

func TestAnotherNetwork(t *testing.T) {
	a := newApp(t, "127.0.0.0/8")
	near, _ := ends(t, a, "127.0.0.1:0")
	to, seen := echo(t, "127.0.0.1:0", nil)
	c := a.port(t, netip.AddrPortFrom(own4, 40000))
	ask(t, c, to)
	a.d.endAll()
	if _, err := near.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("the app hears %v", err)
	}
	ends(t, a, "127.0.0.1:0")
	ask(t, c, to)
	if x, y := <-seen, <-seen; x == y {
		t.Error("the socket of the network before is still used")
	}
}

func TestWhatIsNotOpened(t *testing.T) {
	a := newApp(t, "127.0.0.0/8")
	fragment, other := datagram("100.64.0.7:40000", "127.0.0.1:9"), datagram("100.64.0.7:40000", "127.0.0.1:9")
	fragment[7], other[9] = 1, 47
	for what, p := range map[string][]byte{
		"tunnelled":                   datagram("100.64.0.7:40000", "192.0.2.1:9"),
		"IPv4 in an IPv6 address":     datagram("[fd00::7]:40000", "[::ffff:127.0.0.1]:9"),
		"a fragment":                  fragment,
		"another protocol":            other,
		"not a packet":                {0x45},
		"a header that says too much": append([]byte{0x4f}, datagram("100.64.0.7:40000", "127.0.0.1:9")[1:]...),
	} {
		if a.d.take(p) || len(a.d.sockets) != 0 {
			t.Errorf("%s: taken", what)
		}
	}
	a.d.close()
	if a.d.take(datagram("100.64.0.7:40000", "127.0.0.1:9")) || a.d.take(segment("100.64.0.7:40000", "127.0.0.1:9", syn)) {
		t.Error("taken after its end")
	}
}

// Whoever sends to the phone itself through the TUN doesn't get at what only the phone's own
// apps may reach, and a VPN's connections end with it.
func TestDirectAtTheTUN(t *testing.T) {
	p, _ := newPhone(t)
	d := openTUN(t, p)
	got := reads(t, d)
	phone := newFakeTUN(t)
	made := madeOf(t, phone, "0.0.0.0/0")
	d.swap(made)
	for _, to := range []string{"127.0.0.1:9", "0.0.0.0:9", "224.0.0.1:9", "169.254.0.1:9"} {
		if _, err := phone.phone.Write(datagram("100.64.0.7:40000", to)); err != nil {
			t.Fatal(err)
		}
		next(t, got)
	}
	ended := make(chan struct{})
	made.direct.open[&connection{end: func() { close(ended) }}] = struct{}{}
	d.swap(madeOf(t, newFakeTUN(t), "0.0.0.0/0"))
	<-ended
	if made.direct.take(datagram("100.64.0.7:40000", "192.0.2.1:9")) {
		t.Error("a packet of the VPN before goes direct")
	}
}

func TestADirectPing(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("another system's ping sockets")
	}
	answers := make(chan []byte, 1)
	o, err := newDirect(ways{set: set(t, "127.0.0.0/8", "::1/128")}, &dns.Sites{}, func(p []byte) { answers <- bytes.Clone(p) })
	if err != nil {
		t.Fatal(err)
	}
	defer o.close()
	for _, c := range []struct {
		from, to                 string
		protocol, request, reply byte
	}{{"100.64.0.7", "127.0.0.1", icmp4, 8, 0}, {"fd00::7", "::1", icmp6, 128, 129}} {
		p := datagram(netip.AddrPortFrom(netip.MustParseAddr(c.from), 0).String(), netip.AddrPortFrom(netip.MustParseAddr(c.to), 0).String())
		at := 9
		if p[0]>>4 == 6 {
			at = 6
		}
		p[at] = c.protocol
		copy(p[ipHead(p):], []byte{c.request, 0, 0, 0, 0x12, 0x34, 0, 1})
		if !o.take(p) {
			t.Fatalf("%s isn't taken", c.to)
		}
		got := <-answers
		src, dst, _ := addresses(got)
		if m := got[ipHead(got):]; src.String() != c.to || dst.String() != c.from || !slices.Equal(append(m[:2:2], m[4:]...), append([]byte{c.reply, 0, 0x12, 0x34, 0, 1}, "payload"...)) {
			t.Errorf("%s: % x", c.to, got)
		}
	}
}
