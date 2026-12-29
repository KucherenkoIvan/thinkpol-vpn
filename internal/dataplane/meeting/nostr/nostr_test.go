package nostr

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting/nostr/nostrtest"
)

// at is the relay h, named example.com, over TLS.
func at(t *testing.T, h http.Handler) (Relay, *httptest.Server) {
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	return Relay{URL: "wss://example.com/way?in", Address: s.Listener.Addr().(*net.TCPAddr).AddrPort(), Dial: (&net.Dialer{}).DialContext, Roots: roots}, s
}

func opened(t *testing.T, r Relay) meeting.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := r.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestNotesReachWhoListensForTheirName(t *testing.T) {
	r, _ := at(t, &nostrtest.Relay{})
	a, b := opened(t, r), opened(t, r)
	heard := make(chan []byte)
	go func() {
		defer close(heard)
		for {
			n, err := b.Read()
			if err != nil {
				return
			}
			heard <- n
		}
	}()
	// b hears its own notes, so it knows that the relay has what it listens for.
	sent := func(name string, note []byte) {
		t.Helper()
		if err := a.Post(name, note); err != nil {
			t.Fatal(err)
		}
	}
	listen := func(names ...string) {
		t.Helper()
		if err := b.Listen(names); err != nil {
			t.Fatal(err)
		}
		if err := b.Post(names[0], []byte("listening")); err != nil {
			t.Fatal(err)
		}
		if got := <-heard; string(got) != "listening" {
			t.Fatalf("got %q", got)
		}
	}
	long := bytes.Repeat([]byte{0, 0xff}, 65)
	listen("one", "two")
	sent("three", []byte("not for b"))
	sent("two", long)
	if got := <-heard; !bytes.Equal(got, long) {
		t.Errorf("got %x", got)
	}
	listen("three")
	sent("two", []byte("not any more"))
	sent("three", []byte("now it is"))
	if got := <-heard; string(got) != "now it is" {
		t.Errorf("got %q", got)
	}
}

// A node that listens stays connected while nobody asks.
func TestASilentRelayIsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ours, theirs := net.Pipe()
		s := httptest.NewUnstartedServer(&nostrtest.Relay{})
		s.Listener = &oneConn{conns: make(chan net.Conn, 1), addr: ours.LocalAddr()}
		s.Listener.(*oneConn).conns <- theirs
		s.StartTLS()
		defer s.Close()
		roots := x509.NewCertPool()
		roots.AddCert(s.Certificate())
		c := opened(t, Relay{URL: "wss://example.com", Roots: roots, Dial: func(context.Context, string, string) (net.Conn, error) { return ours, nil }})
		ended := make(chan error, 1)
		go func() {
			_, err := c.Read()
			ended <- err
		}()
		if err := c.Listen([]string{"name"}); err != nil {
			t.Fatal(err)
		}
		bubble.Pass(time.Hour)
		select {
		case err := <-ended:
			t.Error("ended:", err)
		default:
			_ = c.Close()
			<-ended
		}
	})
}

// oneConn accepts what is in conns.
type oneConn struct {
	conns chan net.Conn
	addr  net.Addr
	once  sync.Once
}

func (l *oneConn) Accept() (net.Conn, error) {
	if c, ok := <-l.conns; ok {
		return c, nil
	}
	return nil, net.ErrClosed
}

func (l *oneConn) Close() error {
	l.once.Do(func() { close(l.conns) })
	return nil
}

func (l *oneConn) Addr() net.Addr { return l.addr }

func TestARefusalEndsTheConnection(t *testing.T) {
	r, _ := at(t, &nostrtest.Relay{Refuse: "blocked: not a member"})
	c := opened(t, r)
	if err := c.Post("name", []byte("note")); err != nil {
		t.Fatal(err)
	}
	if note, err := c.Read(); err == nil || !strings.Contains(err.Error(), "not a member") {
		t.Errorf("got %q, %v", note, err)
	}
}

func TestOnlyTheRelayItselfIsTalkedTo(t *testing.T) {
	asked := make(chan string, 10)
	r, _ := at(t, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		asked <- q.Host + q.RequestURI
		http.NotFound(w, q)
	}))
	if _, err := r.Open(context.Background()); err == nil {
		t.Error("a page is no relay")
	}
	if got := <-asked; got != "example.com/way?in" {
		t.Errorf("asked for %v", got)
	}
	other, unknown := r, r
	other.URL = "wss://example.net/"
	unknown.Roots = x509.NewCertPool()
	for _, r := range []Relay{other, unknown} {
		if _, err := r.Open(context.Background()); err == nil {
			t.Error("another's certificate was taken")
		}
	}
	if len(asked) > 0 {
		t.Error("asked behind a wrong certificate")
	}
}

func TestTheHelloIsABrowsers(t *testing.T) {
	hellos := make(chan *tls.ClientHelloInfo, 1)
	s := httptest.NewUnstartedServer(http.NotFoundHandler())
	s.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) { //nolint:gosec // the server's side of a test
		hellos <- h
		return nil, nil
	}}
	s.StartTLS()
	defer s.Close()
	_, _ = Relay{URL: "wss://example.com", Address: s.Listener.Addr().(*net.TCPAddr).AddrPort(), Dial: (&net.Dialer{}).DialContext}.Open(context.Background())
	h := <-hellos
	if h.ServerName != "example.com" || !slices.Equal(h.SupportedProtos, []string{"http/1.1"}) {
		t.Errorf("hello for %q with %q", h.ServerName, h.SupportedProtos)
	}
	if first := h.CipherSuites[0]; first&0x0f0f != 0x0a0a {
		t.Errorf("no GREASE as Chrome has: %x", h.CipherSuites)
	}
}

func TestOpenEndsWithItsContext(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	r := Relay{URL: "wss://example.com", Address: netip.MustParseAddrPort(l.Addr().String()), Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, address)
		cancel() // the handshake is never answered
		return c, err
	}}
	if _, err := r.Open(ctx); err == nil {
		t.Error("opened")
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{
		`["EVENT","x",{"content":"AAAA"}]`, `["EVENT","x",{"content":7}]`, `["OK","id",false,"no"]`, `["OK","id",true,""]`,
		`["CLOSED","x","auth-required: "]`, `["EOSE","x"]`, `["NOTICE","x"]`, `["AUTH","x"]`, `["EVENT","x",null]`, `null`, `[[[`, `["OK",null,null]`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, m []byte) {
		if note, err := parse(m); note != nil && err != nil || len(note) > len(m) {
			t.Errorf("%q, %v", note, err)
		}
	})
}
