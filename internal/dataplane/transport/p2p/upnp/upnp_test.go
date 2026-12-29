package upnp

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
)

// fakeRouter is a UPnP router at 127.0.0.1.
type fakeRouter struct {
	http          *httptest.Server
	ssdp          *net.UDPConn
	searches      int
	requests      chan soap
	location      string // "": its own
	control       string
	onlyPermanent bool
	conflict      bool
	silent        bool
	lost          int           // of the first questions
	takes         time.Duration // to answer
}

type soap struct {
	Action string
	Port   uint16 `xml:"NewExternalPort"`
	Inner  uint16 `xml:"NewInternalPort"`
	Client string `xml:"NewInternalClient"`
	Proto  string `xml:"NewProtocol"`
	Lease  int    `xml:"NewLeaseDuration"`
}

func newFakeRouter(t *testing.T) *fakeRouter {
	f := &fakeRouter{requests: make(chan soap, 100), control: "/control"}
	f.http = httptest.NewServer(f)
	t.Cleanup(f.http.Close)
	var err error
	if f.ssdp, err = listenLoopback(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.ssdp.Close() })
	return f
}

func (f *fakeRouter) serveSSDP() {
	buf := make([]byte, 2048)
	for {
		n, from, err := f.ssdp.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		if f.lost > 0 {
			f.lost--
			continue
		}
		if f.silent || !strings.HasPrefix(string(buf[:n]), "M-SEARCH * HTTP/1.1\r\n") {
			continue
		}
		time.Sleep(f.takes) //nolint:forbidigo // a router's own pace, on real sockets
		location := f.location
		if location == "" {
			location = f.http.URL + "/desc.xml"
		}
		_, _ = f.ssdp.WriteToUDPAddrPort([]byte("junk"), from)
		_, _ = f.ssdp.WriteToUDPAddrPort([]byte("HTTP/1.1 200 OK\r\nCACHE-CONTROL: max-age=120\r\nLOCATION: "+location+"\r\nEXT:\r\n\r\n"), from)
	}
}

func (f *fakeRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/desc.xml", "/long.xml":
		if r.URL.Path == "/long.xml" {
			_, _ = io.WriteString(w, "<!--"+strings.Repeat("x", maxRouterAnswer)+"-->")
		}
		_, _ = io.WriteString(w, `<root xmlns="urn:schemas-upnp-org:device-1-0"><device>
<serviceList><service><serviceType>urn:schemas-upnp-org:service:Layer3Forwarding:1</serviceType><controlURL>/wrong</controlURL></service></serviceList>
<deviceList><device><deviceList><device><serviceList><service>
<serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType><controlURL>`+f.control+`</controlURL>
</service></serviceList></device></deviceList></device></deviceList></device></root>`)
	case "/redirect":
		http.Redirect(w, r, "/desc.xml", http.StatusFound)
	case "/control":
		f.soap(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeRouter) soap(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Body struct {
			Call struct {
				XMLName xml.Name
				soap
			} `xml:",any"`
		}
	}
	if err := xml.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	q := in.Body.Call.soap
	q.Action = in.Body.Call.XMLName.Local
	if want := `"` + in.Body.Call.XMLName.Space + "#" + q.Action + `"`; r.Header.Get("SOAPAction") != want {
		http.Error(w, "SOAPAction", http.StatusBadRequest)
		return
	}
	f.requests <- q
	code := 0
	switch {
	case q.Action != "AddPortMapping":
	case f.conflict:
		code = 718
	case f.onlyPermanent && q.Lease != 0:
		code = onlyPermanent
	}
	if code != 0 {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprintf(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><s:Fault><detail><UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>%d</errorCode></UPnPError></detail></s:Fault></s:Body></s:Envelope>`, code)
		return
	}
	_, _ = fmt.Fprintf(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:%[1]sResponse xmlns:u="%[2]s"><NewExternalIPAddress>100.64.7.7</NewExternalIPAddress></u:%[1]sResponse></s:Body></s:Envelope>`, q.Action, in.Body.Call.XMLName.Space)
}

func listenLoopback(context.Context) (*net.UDPConn, error) {
	return net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
}

var loopbackNetwork = p2p.Network{Local: netip.MustParseAddr("127.0.0.1"), Gateway: netip.MustParseAddr("127.0.0.1")}

// socket is what a mapping is for.
type socket struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func newSocket(t *testing.T) *socket {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &socket{ctx, cancel}
}

func (*socket) port() uint16 { return 40001 }

func (f *fakeRouter) asker(t *testing.T) (*router, *socket) {
	r := newRouter(func(ctx context.Context) (*net.UDPConn, error) {
		f.searches++
		return listenLoopback(ctx)
	}, nil, slog.New(slog.DiscardHandler))
	r.ssdp = []netip.AddrPort{f.ssdp.LocalAddr().(*net.UDPAddr).AddrPort()}
	go f.serveSSDP()
	return r, newSocket(t)
}

func (f *fakeRouter) next(t *testing.T, action string) soap {
	t.Helper()
	select {
	case q := <-f.requests:
		if q.Action != action {
			t.Fatalf("the router was asked for %v, want %s", q, action)
		}
		return q
	case <-time.After(10 * time.Second):
		t.Fatalf("no %s", action)
		return soap{}
	}
}

func TestTheRouterOpensAPort(t *testing.T) {
	for name, permanent := range map[string]bool{"for an hour": false, "without an end": true} {
		t.Run(name, func(t *testing.T) {
			f := newFakeRouter(t)
			f.onlyPermanent = permanent
			r, s := f.asker(t)
			got := r.Open(context.Background(), s.ctx, loopbackNetwork, s.port())
			if want := netip.AddrPortFrom(netip.MustParseAddr("100.64.7.7"), s.port()); got != want {
				t.Fatalf("got %v, want %v", got, want)
			}
			f.next(t, "GetExternalIPAddress")
			if q := f.next(t, "AddPortMapping"); q.Port != s.port() || q.Inner != s.port() || q.Client != "127.0.0.1" || q.Proto != "UDP" || q.Lease != 3600 {
				t.Errorf("asked for %+v", q)
			}
			if permanent {
				if q := f.next(t, "AddPortMapping"); q.Lease != 0 {
					t.Errorf("asked for %+v", q)
				}
			}
			s.cancel()
			if q := f.next(t, "DeletePortMapping"); q.Port != s.port() || q.Proto != "UDP" {
				t.Errorf("deleted %+v", q)
			}
			if f.searches != 1 {
				t.Errorf("%d searches", f.searches)
			}
		})
	}
}

func TestARouterNotBelieved(t *testing.T) {
	const elsewhere = "http://192.0.2.7/desc.xml"
	tests := map[string]func(f *fakeRouter, n *p2p.Network){
		"silent": func(f *fakeRouter, _ *p2p.Network) { f.silent = true },
		"not the gateway": func(f *fakeRouter, n *p2p.Network) {
			n.Gateway, f.location = netip.MustParseAddr("192.0.2.7"), elsewhere
		},
		"its description is elsewhere": func(f *fakeRouter, _ *p2p.Network) { f.location = elsewhere },
		"it takes requests elsewhere":  func(f *fakeRouter, _ *p2p.Network) { f.control = elsewhere },
		"it redirects":                 func(f *fakeRouter, _ *p2p.Network) { f.location = f.http.URL + "/redirect" },
		"its description is too long":  func(f *fakeRouter, _ *p2p.Network) { f.location = f.http.URL + "/long.xml" },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel() // most wait for a better answer
			f, n := newFakeRouter(t), loopbackNetwork
			change(f, &n)
			r, s := f.asker(t)
			r.client.Transport = onlyLoopback{t, r.client.Transport}
			for range 2 {
				if got := r.Open(context.Background(), s.ctx, n, s.port()); got.IsValid() {
					t.Fatalf("got %v", got)
				}
			}
			if len(f.requests) != 0 {
				t.Error("asked for a port")
			}
			if f.searches != 1 {
				t.Errorf("%d searches on one network", f.searches)
			}
		})
	}
}

// A router may take the second that MX gives it.
func TestASlowRouterIsFoundThoughAQuestionIsLost(t *testing.T) {
	f := newFakeRouter(t)
	f.lost, f.takes = 1, 900*time.Millisecond
	r, s := f.asker(t)
	if got := r.Open(context.Background(), s.ctx, loopbackNetwork, s.port()); !got.IsValid() {
		t.Error("no port")
	}
}

type onlyLoopback struct {
	t *testing.T
	http.RoundTripper
}

func (o onlyLoopback) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "127.0.0.1" {
		o.t.Errorf("a request to %s", r.URL)
		return nil, net.ErrClosed
	}
	return o.RoundTripper.RoundTrip(r)
}

type inMemory struct{ http.Handler }

func (h inMemory) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	for k, v := range r.Header { // as a server reads them
		r.Header[http.CanonicalHeaderKey(k)] = v
	}
	h.ServeHTTP(w, r)
	return w.Result(), nil
}

// inBubble is f known already, without a socket of its own.
func (f *fakeRouter) inBubble(t *testing.T) (*router, *socket) {
	f.requests = make(chan soap, 100)
	r := newRouter(nil, nil, slog.New(slog.DiscardHandler))
	r.client = &http.Client{Transport: inMemory{f}}
	r.of, r.found = loopbackNetwork, &gateway{control: "http://127.0.0.1/control", service: "x:1"}
	return r, newSocket(t)
}

func TestAnOpenPortIsRenewed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeRouter{}
		r, s := f.inBubble(t)
		if got := r.Open(context.Background(), s.ctx, loopbackNetwork, s.port()); !got.IsValid() {
			t.Fatal("no port")
		}
		f.next(t, "GetExternalIPAddress")
		f.next(t, "AddPortMapping")
		for range 5 {
			bubble.Pass(lease - time.Minute)
			if len(f.requests) == 0 {
				t.Fatal("not renewed within its lease")
			}
			for len(f.requests) > 0 {
				f.next(t, "AddPortMapping")
			}
		}
		s.cancel()
		synctest.Wait()
		f.next(t, "DeletePortMapping")
		bubble.Pass(2 * lease)
		if len(f.requests) != 0 {
			t.Error("still asking after the link closed")
		}
	})
}

// It may have restarted with its control elsewhere.
func TestARouterThatStopsAnsweringIsLookedForAgain(t *testing.T) {
	f := newFakeRouter(t)
	r, s := f.asker(t)
	r.of, r.found = loopbackNetwork, &gateway{control: "http://127.0.0.1:1/control", service: "x:1"}
	if got := r.Open(context.Background(), s.ctx, loopbackNetwork, s.port()); got.IsValid() {
		t.Fatalf("got %v", got)
	}
	if got := r.Open(context.Background(), s.ctx, loopbackNetwork, s.port()); !got.IsValid() {
		t.Error("not found again")
	}
}

func TestAMissedRouterIsLookedForAgainLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		searches := 0
		r := &router{log: slog.New(slog.DiscardHandler), listen: func(context.Context) (*net.UDPConn, error) {
			searches++
			return nil, net.ErrClosed
		}}
		for _, want := range []int{1, 1, 2} {
			if r.find(context.Background(), loopbackNetwork) != nil || searches != want {
				t.Fatalf("%d searches, want %d", searches, want)
			}
			bubble.Pass(6 * time.Second) // twice that is less than p2p leaves between two ways
		}
	})
}

// Not this machine's mapping: deleting it would close somebody else's port.
func TestAPortTakenAtTheRouter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeRouter{conflict: true}
		r, s := f.inBubble(t)
		if got := r.Open(context.Background(), s.ctx, loopbackNetwork, s.port()); got.IsValid() {
			t.Fatalf("got %v", got)
		}
		f.next(t, "GetExternalIPAddress")
		f.next(t, "AddPortMapping")
		s.cancel()
		synctest.Wait()
		if len(f.requests) != 0 {
			t.Errorf("then asked for %v", <-f.requests)
		}
	})
}
