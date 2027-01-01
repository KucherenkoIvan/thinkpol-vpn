package dns

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/miekg/dns"
)

// errNotAnAnswer: someone may be guessing at the query to answer it first, so
// it is asked again over TCP.
var errNotAnAnswer = errors.New("dns: a datagram from the upstream that doesn't answer the query")

type dialFunc func(ctx context.Context, network, address string) (net.Conn, error)

func dialWith(control func(network, address string, c syscall.RawConn) error) dialFunc {
	return (&net.Dialer{Control: control}).DialContext
}

type exchangeFunc func(ctx context.Context, m *dns.Msg, srv netip.AddrPort, dial dialFunc, timeout time.Duration) (*dns.Msg, error)

// Each try has an ID of its own.
func exchangeWith(ctx context.Context, m *dns.Msg, srv netip.AddrPort, dial dialFunc, timeout time.Duration) (*dns.Msg, error) {
	q := m.Copy()
	q.Id = dns.Id()
	r, err := exchangeUDP(ctx, q, srv, dial, timeout)
	if errors.Is(err, errNotAnAnswer) || err == nil && r.Truncated {
		q.Id = dns.Id()
		return exchangeTCP(ctx, q, srv, dial, timeout)
	}
	return r, err
}

func exchangeTCP(ctx context.Context, q *dns.Msg, srv netip.AddrPort, dial dialFunc, timeout time.Duration) (*dns.Msg, error) {
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c, err := dial(dialCtx, "tcp", srv.String())
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	r, _, err := (&dns.Client{Net: "tcp", Timeout: timeout}).ExchangeWithConn(q, &dns.Conn{Conn: c})
	if err == nil && !isAnswerTo(r, q) {
		err = errNotAnAnswer
	}
	return r, err
}

// A connected socket only receives what comes from srv's address and port, and its
// source port is picked afresh for each query. Halfway through timeout the query is
// sent once more: it or its answer may have been lost.
func exchangeUDP(ctx context.Context, q *dns.Msg, srv netip.AddrPort, dial dialFunc, timeout time.Duration) (*dns.Msg, error) {
	out, err := q.Pack()
	if err != nil {
		return nil, err
	}
	c, err := dial(ctx, "udp", srv.String())
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	send := func() error {
		if err := c.SetDeadline(time.Now().Add(timeout / 2)); err != nil {
			return err
		}
		_, err := c.Write(out)
		return err
	}
	if err := send(); err != nil {
		return nil, err
	}
	again := false
	// One byte more than we asked the server to keep to: a bigger
	// datagram doesn't fit and is no answer.
	buf := make([]byte, upstreamUDPSize+1)
	for {
		n, err := c.Read(buf)
		if isMessageSize(err) {
			// Windows: a datagram bigger than buf. The socket is connected, so it
			// came from srv.
			return nil, errNotAnAnswer
		}
		if errors.Is(err, os.ErrDeadlineExceeded) && !again {
			again = true
			if err = send(); err == nil {
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		r := new(dns.Msg)
		if n > upstreamUDPSize || r.Unpack(buf[:n]) != nil {
			return nil, errNotAnAnswer
		}
		// An attacker off the path to srv must spoof its address and port and hit
		// our source port (about 15 bits on Linux) to reach the socket at all; the
		// first datagram that does with a wrong ID or question ends the UDP try.
		// So a flood buys one ID guess per query, at 1 in 65536 only because
		// dns.Id draws from crypto/rand, and it must land before srv's answer. An
		// attacker on the path can still answer first: plain DNS has no defense
		// against that, only DoT or DNSSEC validation would.
		if !isAnswerTo(r, q) {
			return nil, errNotAnAnswer
		}
		return r, nil
	}
}

// Only a failure may leave the question out (some servers do).
func isAnswerTo(r, q *dns.Msg) bool {
	if !r.Response || r.Id != q.Id || r.Opcode != q.Opcode {
		return false
	}
	if len(r.Question) == 0 {
		return r.Rcode != dns.RcodeSuccess && r.Rcode != dns.RcodeNameError
	}
	a, b := r.Question[0], q.Question[0]
	return len(r.Question) == 1 && strings.EqualFold(a.Name, b.Name) && a.Qtype == b.Qtype && a.Qclass == b.Qclass
}
