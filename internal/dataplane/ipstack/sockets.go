//go:build !windows

package ipstack

import (
	"errors"
	"net/netip"
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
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
	*os.File
	Target // what an address stands for
	owner  netip.Addr
	raw    syscall.RawConn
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
		var err error
		if s, err = f.openSocket(of.Protocol, to.At); err != nil {
			return true
		}
		s.Target, s.owner = to, owner
		f.sockets[at] = s
		go f.answers(at, s)
	}
	s.used = time.Now()
	_ = s.raw.Write(func(fd uintptr) bool {
		_ = unix.Sendto(int(fd), payloadOf(of.Protocol, p), 0, sockaddr(netip.AddrPortFrom(to.At, of.To.Port())))
		return true
	})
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

var buffers = sync.Pool{New: func() any { b := make([]byte, room+1<<16); return &b }}

// answers takes the socket's to the sender until nobody has used it for a while.
func (f *Forwarder) answers(at port, s *socket) {
	defer func() { _ = s.Close() }()
	var failed error
	next := func(fd uintptr) bool {
		b := buffers.Get().(*[]byte) // not while it waits
		defer buffers.Put(b)
		n, from, err := unix.Recvfrom(int(fd), (*b)[room:], 0)
		if errors.Is(err, unix.EAGAIN) {
			return false
		}
		if err != nil {
			failed = err
			return true
		}
		of := packet.Flow{Protocol: at.protocol, From: at.AddrPort, To: fromSockaddr(from)}
		t := Target{At: of.To.Addr()}
		if at.stands.IsValid() && t.At == s.At {
			t, of.To = s.Target, netip.AddrPortFrom(at.stands, of.To.Port())
		}
		f.mu.Lock()
		goes := f.goes(t)
		s.used = time.Now()
		f.mu.Unlock()
		if goes {
			f.Out(answer(of, (*b)[:room+n]))
		}
		return true
	}
	for f.waits(at, s) {
		for err := error(nil); err == nil; err = errors.Join(err, failed) {
			err = s.raw.Read(next)
		}
		if failed != nil {
			break
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sockets[at] == s {
		delete(f.sockets, at)
	}
}

// openSocket makes one for pings too, where the system lets everybody have them.
func (f *Forwarder) openSocket(protocol byte, to netip.Addr) (*socket, error) {
	network, family := "udp6", unix.AF_INET6
	if to.Is4() {
		network, family = "udp4", unix.AF_INET
	}
	fd, err := unix.Socket(family, unix.SOCK_DGRAM, int(protocol))
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(fd)
	err = unix.SetNonblock(fd, true)
	s := &socket{File: os.NewFile(uintptr(fd), "")}
	if err == nil {
		s.raw, err = s.SyscallConn()
	}
	if err == nil && f.Control != nil {
		err = f.Control(network, netip.AddrPortFrom(to, 0).String(), s.raw)
	}
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func sockaddr(a netip.AddrPort) unix.Sockaddr {
	if a.Addr().Is4() {
		return &unix.SockaddrInet4{Port: int(a.Port()), Addr: a.Addr().As4()}
	}
	return &unix.SockaddrInet6{Port: int(a.Port()), Addr: a.Addr().As16()}
}

func fromSockaddr(a unix.Sockaddr) netip.AddrPort {
	switch a := a.(type) {
	case *unix.SockaddrInet4:
		return netip.AddrPortFrom(netip.AddrFrom4(a.Addr), uint16(a.Port))
	case *unix.SockaddrInet6:
		return netip.AddrPortFrom(netip.AddrFrom16(a.Addr), uint16(a.Port))
	}
	return netip.AddrPort{}
}
