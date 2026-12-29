// Package upnp is p2p's router port by UPnP IGD: SSDP, a description in XML, SOAP
// requests. Anyone on the network can answer SSDP, so only what is at the gateway's own
// address is believed.
package upnp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
)

const (
	searchFor = 1200 * time.Millisecond // a router may take the second MX gives it
	askTimes  = 3                       // in a search: a question or its answer may get lost
	openFor   = 2 * time.Second         // the search and the requests: both ends' fit in one Dial
	// missFor is less than p2p leaves between two ways to a peer: each looks for a router
	// that didn't answer, which may have been starting.
	missFor   = 10 * time.Second
	deleteFor = 3 * time.Second
	lease     = time.Hour

	maxRouterAnswer = 256 << 10
)

type router struct {
	listen func(ctx context.Context) (*net.UDPConn, error)
	client *http.Client
	log    *slog.Logger
	ssdp   []netip.AddrPort // the multicast address, and the gateway's own if its Addr is unset

	mu     sync.Mutex
	of     p2p.Network
	found  *gateway
	missed time.Time // when of's router was last looked for in vain
}

type gateway struct {
	control string // the service's URL
	service string // its type
}

// New's sockets come from listen, and its connections go through control.
func New(listen func(ctx context.Context) (*net.UDPConn, error), control func(network, address string, c syscall.RawConn) error, log *slog.Logger) p2p.Router {
	return newRouter(listen, control, log)
}

func newRouter(listen func(ctx context.Context) (*net.UDPConn, error), control func(network, address string, c syscall.RawConn) error, log *slog.Logger) *router {
	d := net.Dialer{Control: control}
	return &router{
		listen: listen, log: log,
		ssdp: []netip.AddrPort{netip.AddrPortFrom(netip.Addr{}, 1900), netip.MustParseAddrPort("239.255.255.250:1900")},
		client: &http.Client{
			Transport:     &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true, MaxResponseHeaderBytes: 16 << 10},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (r *router) Open(ctx, life context.Context, n p2p.Network, port uint16) netip.AddrPort {
	if !n.Gateway.Is4() || !n.Local.Is4() {
		return netip.AddrPort{}
	}
	ctx, cancel := context.WithTimeout(ctx, openFor)
	defer cancel()
	g := r.find(ctx, n)
	if g == nil {
		return netip.AddrPort{}
	}
	m := mapping{r: r, g: g, local: n.Local, port: port, lease: lease}
	outside, err := m.outside(ctx)
	if err == nil {
		err = m.add(ctx)
	}
	refused := errors.As(err, new(refusal))
	// Without an answer the port may be open all the same.
	if m.tried && !refused {
		go m.keep(life)
	}
	if err != nil {
		if !refused {
			r.forget(g)
		}
		r.log.Debug("the router opened no port", "err", err)
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(outside, m.port)
}

// forget has the router looked for again: it may have restarted elsewhere.
func (r *router) forget(g *gateway) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.found == g {
		r.found, r.missed = nil, time.Time{}
	}
}

// find remembers its answer while the network is the same.
func (r *router) find(ctx context.Context, n p2p.Network) *gateway {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.of == n && (r.found != nil || time.Since(r.missed) < missFor) {
		return r.found
	}
	g, err := r.search(ctx, n.Gateway)
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		level := slog.LevelDebug
		if r.of != n {
			level = slog.LevelInfo
		}
		r.log.Log(ctx, level, "no router to ask for a port", "err", redact.Error(err))
	}
	r.of, r.found, r.missed = n, g, time.Now()
	return g
}

func (r *router) search(ctx context.Context, at netip.Addr) (*gateway, error) {
	c, err := r.listen(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	for range askTimes {
		for _, to := range r.ssdp {
			if !to.Addr().IsValid() {
				to = netip.AddrPortFrom(at, to.Port())
			}
			_, _ = c.WriteToUDPAddrPort([]byte("M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 1\r\n"+
				"ST: urn:schemas-upnp-org:device:InternetGatewayDevice:1\r\n\r\n"), to)
		}
		_ = c.SetReadDeadline(time.Now().Add(searchFor / askTimes))
		var location *url.URL
		if location, err = readLocation(c, at); err == nil {
			return r.describe(ctx, location, at)
		}
	}
	return nil, err
}

// readLocation returns where the gateway says its description is.
func readLocation(c *net.UDPConn, at netip.Addr) (*url.URL, error) {
	buf := make([]byte, 2048)
	for {
		n, from, err := c.ReadFromUDPAddrPort(buf)
		if err != nil {
			return nil, err
		}
		if from.Addr().Unmap() != at {
			continue
		}
		resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(buf[:n])), nil)
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if location, err := atGateway(nil, resp.Header.Get("Location"), at); err == nil {
			return location, nil
		}
	}
}

// atGateway refuses a URL that isn't the gateway's.
func atGateway(base *url.URL, ref string, at netip.Addr) (*url.URL, error) {
	u, err := url.Parse(ref)
	if err != nil {
		return nil, err
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err != nil || ip != at || u.Scheme != "http" {
		return nil, fmt.Errorf("upnp: %q isn't at the gateway", ref)
	}
	return u, nil
}

type device struct {
	Services []struct {
		Type    string `xml:"serviceType"`
		Control string `xml:"controlURL"`
	} `xml:"serviceList>service"`
	Devices []device `xml:"deviceList>device"`
}

func (r *router) describe(ctx context.Context, location *url.URL, at netip.Addr) (*gateway, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
	if err != nil {
		return nil, err
	}
	var root struct {
		Base   string `xml:"URLBase"`
		Device device `xml:"device"`
	}
	if err := r.do(req, &root); err != nil {
		return nil, err
	}
	base := location
	if root.Base != "" {
		if base, err = atGateway(location, root.Base, at); err != nil {
			return nil, err
		}
	}
	for left := []device{root.Device}; len(left) > 0; {
		d := left[0]
		left = append(left[1:], d.Devices...)
		for _, sv := range d.Services {
			if !strings.HasPrefix(sv.Type, "urn:schemas-upnp-org:service:WANIPConnection:") && !strings.HasPrefix(sv.Type, "urn:schemas-upnp-org:service:WANPPPConnection:") {
				continue
			}
			if u, err := atGateway(base, sv.Control, at); err == nil {
				return &gateway{control: u.String(), service: sv.Type}, nil
			}
		}
	}
	return nil, errors.New("upnp: the gateway opens no ports")
}

// refusal is an answer that says no, with UPnP's error code or 0.
type refusal struct{ status, code int }

func (e refusal) Error() string {
	return fmt.Sprintf("upnp: the router refused: HTTP %d, UPnP error %d", e.status, e.code)
}

const onlyPermanent = 725 // OnlyPermanentLeasesSupported

func (r *router) do(req *http.Request, into any) error {
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body := io.LimitReader(resp.Body, maxRouterAnswer)
	if resp.StatusCode != http.StatusOK {
		var fault struct {
			Code int `xml:"Body>Fault>detail>UPnPError>errorCode"`
		}
		_ = xml.NewDecoder(body).Decode(&fault)
		return refusal{resp.StatusCode, fault.Code}
	}
	if into == nil {
		return nil
	}
	return xml.NewDecoder(body).Decode(into)
}

type mapping struct {
	r     *router
	g     *gateway
	local netip.Addr
	port  uint16
	lease time.Duration // 0: the router takes only mappings without an end
	tried bool
}

// call's args are XML.
func (m *mapping) call(ctx context.Context, action, args string, into any) error {
	body := `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body>` +
		`<u:` + action + ` xmlns:u="` + m.g.service + `">` + args + `</u:` + action + `></s:Body></s:Envelope>`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.g.control, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header.Set("User-Agent", "")
	req.Header["SOAPAction"] = []string{`"` + m.g.service + `#` + action + `"`}
	return m.r.do(req, into)
}

func (m *mapping) outside(ctx context.Context) (netip.Addr, error) {
	var a struct {
		IP string `xml:"Body>GetExternalIPAddressResponse>NewExternalIPAddress"`
	}
	if err := m.call(ctx, "GetExternalIPAddress", "", &a); err != nil {
		return netip.Addr{}, err
	}
	return netip.ParseAddr(strings.TrimSpace(a.IP))
}

func (m *mapping) which() string {
	return fmt.Sprintf(`<NewRemoteHost></NewRemoteHost><NewExternalPort>%d</NewExternalPort><NewProtocol>UDP</NewProtocol>`, m.port)
}

func (m *mapping) add(ctx context.Context) error {
	m.tried = true
	args := func() string {
		return m.which() + fmt.Sprintf(`<NewInternalPort>%d</NewInternalPort><NewInternalClient>%v</NewInternalClient><NewEnabled>1</NewEnabled>`+
			`<NewPortMappingDescription>udp</NewPortMappingDescription><NewLeaseDuration>%d</NewLeaseDuration>`, m.port, m.local, int(m.lease.Seconds()))
	}
	err := m.call(ctx, "AddPortMapping", args(), nil)
	if no := (refusal{}); errors.As(err, &no) && no.code == onlyPermanent && m.lease != 0 {
		m.lease = 0
		err = m.call(ctx, "AddPortMapping", args(), nil)
	}
	return err
}

// keep renews the mapping until ctx ends, then deletes it.
func (m *mapping) keep(ctx context.Context) {
	renew := time.NewTicker(lease / 3)
	defer renew.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-renew.C:
			if m.lease != 0 {
				rctx, cancel := context.WithTimeout(ctx, openFor)
				_ = m.add(rctx) // refused or lost, there is one more before the end
				cancel()
			}
		}
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteFor)
	defer cancel()
	if err := m.call(dctx, "DeletePortMapping", m.which(), nil); err != nil {
		m.r.log.Debug("the router kept the port open", "err", err)
	}
}
