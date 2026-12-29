package ipstack

import (
	"errors"
	"net/netip"
	"os"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip/header"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
)

const (
	// UnusedFor is the least that a NAT keeps a UDP port open (RFC 4787).
	UnusedFor = 2 * time.Minute
	// room is for the headers ahead of an answer.
	room = header.IPv6MinimumSize + header.UDPMinimumSize
)

// port is a sender's end; a ping's has its identifier. stands is the address that it sends to,
// if that stands for another.
type port struct {
	protocol byte
	netip.AddrPort
	stands netip.Addr
}

type socket struct {
	*conn
	Target // what an address stands for
	owner  netip.Addr
	used   time.Time
}

// send is false for what may not go. What doesn't leave at once is dropped, as a full network
// does.
func (f *Forwarder) send(of packet.Flow, p []byte) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	at := port{protocol: of.Protocol, AddrPort: of.From}
	to, stands := f.targetOf(of.To.Addr())
	if stands {
		at.stands = of.To.Addr()
	}
	s := f.sockets[at]
	if s != nil && stands {
		to = s.Target
	}
	if !f.goes(to) {
		return false
	}
	if s == nil {
		owner, ok := f.ownerOf(of.From.Addr())
		if !ok {
			return false
		}
		f.makeRoom(owner)
		c, err := openConn(of.Protocol, to.At, f.Control)
		if err != nil {
			return true
		}
		s = &socket{conn: c, Target: to, owner: owner}
		f.sockets[at] = s
		go f.answers(at, s)
	}
	s.used = time.Now()
	s.send(payloadOf(of.Protocol, p), netip.AddrPortFrom(to.At, of.To.Port()))
	return true
}

// makeRoom ends the longest unused socket of an owner who has as many as one may, or of whoever
// has most when all are taken.
func (f *Forwarder) makeRoom(owner netip.Addr) {
	n, most := map[netip.Addr]int{}, owner
	for _, s := range f.sockets {
		if n[s.owner]++; n[s.owner] > n[most] {
			most = s.owner
		}
	}
	switch {
	case n[owner] >= f.Sockets.One:
		most = owner
	case len(f.sockets) < f.Sockets.All:
		return
	}
	var last port
	for at, s := range f.sockets {
		if l := f.sockets[last]; s.owner == most && (l == nil || s.used.Before(l.used)) {
			last = at
		}
	}
	f.endSocket(last)
}

// endSocket leaves the closing to answers, which may be waiting for mu: a close waits for it.
func (f *Forwarder) endSocket(at port) {
	_ = f.sockets[at].SetReadDeadline(time.Now())
	delete(f.sockets, at)
}

// waits has the socket's reads fail once it is unused for long enough, and is false when it is.
func (f *Forwarder) waits(at port, s *socket) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sockets[at] != s {
		return false
	}
	left := UnusedFor - time.Since(s.used)
	if left <= 0 {
		delete(f.sockets, at)
		return false
	}
	return s.SetReadDeadline(time.Now().Add(left)) == nil
}

// answers takes the socket's to the sender until nobody has used it for a while.
func (f *Forwarder) answers(at port, s *socket) {
	defer func() { _ = s.Close() }()
	got := func(b []byte, from netip.AddrPort) {
		of := packet.Flow{Protocol: at.protocol, From: at.AddrPort, To: from}
		t := Target{At: from.Addr()}
		if at.stands.IsValid() && t.At == s.At {
			t, of.To = s.Target, netip.AddrPortFrom(at.stands, from.Port())
		}
		f.mu.Lock()
		goes := f.goes(t)
		s.used = time.Now()
		f.mu.Unlock()
		if goes {
			f.Out(answer(of, b))
		}
	}
	for f.waits(at, s) {
		var err error
		for err == nil {
			err = s.receive(got)
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sockets[at] == s {
		delete(f.sockets, at)
	}
}

func udpOf(a netip.Addr) string {
	if a.Is4() {
		return "udp4"
	}
	return "udp6"
}
