package android

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
)

const (
	// maxSockets is UDP's and ping's: one more takes the place of the longest unused.
	maxSockets = 512
	// unusedFor is the least that a NAT keeps a UDP port open (RFC 4787).
	unusedFor = 2 * time.Minute

	icmp4, icmp6 = 1, 58
	// room is for the headers ahead of an answer.
	room = header.IPv6MinimumSize + header.UDPMinimumSize
)

// port is an app's end; a ping's has its identifier. site is the site's address that it sends
// to, if it is one.
type port struct {
	protocol byte
	netip.AddrPort
	site netip.Addr
}

type socket struct {
	*os.File
	target // a site's
	raw    syscall.RawConn
	used   time.Time
}

// send is false for what doesn't go direct. What doesn't leave at once is dropped, as a full
// network does.
func (o *direct) send(f flow, packet []byte) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	at := port{protocol: f.protocol, AddrPort: f.from}
	if dns.IsSite(f.to.Addr()) {
		at.site = f.to.Addr()
	}
	s := o.sockets[at]
	var to target
	if s != nil && at.site.IsValid() {
		to = s.target
	} else if all := o.targets(f.to.Addr()); len(all) > 0 {
		to = all[0]
	}
	if !o.goes(to) {
		return false
	}
	if s == nil {
		if len(o.sockets) >= maxSockets {
			o.endUnused()
		}
		var err error
		if s, err = openSocket(f.protocol, to.at.Is4()); err != nil {
			return true
		}
		s.target = to
		o.sockets[at] = s
		go o.answers(at, s)
	}
	s.used = time.Now()
	_ = s.raw.Write(func(fd uintptr) bool {
		_ = unix.Sendto(int(fd), payloadOf(f.protocol, packet), 0, sockaddr(netip.AddrPortFrom(to.at, f.to.Port())))
		return true
	})
	return true
}

func (o *direct) endUnused() {
	var last port
	for at, s := range o.sockets {
		if l := o.sockets[last]; l == nil || s.used.Before(l.used) {
			last = at
		}
	}
	o.endSocket(last)
}

// endSocket leaves the closing to answers, which may be waiting for mu: a close waits for it.
func (o *direct) endSocket(at port) {
	_ = o.sockets[at].SetReadDeadline(time.Now())
	delete(o.sockets, at)
}

// waits has the socket's reads fail once it is unused for long enough, and is false when it is.
func (o *direct) waits(at port, s *socket) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.sockets[at] != s {
		return false
	}
	left := unusedFor - time.Since(s.used)
	if left <= 0 {
		delete(o.sockets, at)
		return false
	}
	return s.SetReadDeadline(time.Now().Add(left)) == nil
}

var buffers = sync.Pool{New: func() any { b := make([]byte, room+1<<16); return &b }}

// answers takes the socket's to the app until nobody has used it for a while.
func (o *direct) answers(at port, s *socket) {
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
		f := flow{at.protocol, at.AddrPort, fromSockaddr(from)}
		of := target{at: f.to.Addr()}
		if at.site.IsValid() && of.at == s.at {
			of, f.to = s.target, netip.AddrPortFrom(at.site, f.to.Port())
		}
		o.mu.Lock()
		goes := o.goes(of)
		s.used = time.Now()
		o.mu.Unlock()
		if goes {
			o.out(answer(f, (*b)[:room+n]))
		}
		return true
	}
	for o.waits(at, s) {
		for err := error(nil); err == nil; err = errors.Join(err, failed) {
			err = s.raw.Read(next)
		}
		if failed != nil {
			break
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.sockets[at] == s {
		delete(o.sockets, at)
	}
}

// openSocket makes one for pings too, which Android lets every app have.
func openSocket(protocol byte, is4 bool) (*socket, error) {
	family := unix.AF_INET6
	if is4 {
		family = unix.AF_INET
	}
	fd, err := unix.Socket(family, unix.SOCK_DGRAM, int(protocol))
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(fd)
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	s := &socket{File: os.NewFile(uintptr(fd), "")}
	s.raw, err = s.SyscallConn()
	return s, err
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

// pingOf is an echo request's flow, from its identifier, or that of the request that p answers.
func pingOf(p []byte, answer bool) (flow, bool) {
	src, dst, ok := addresses(p)
	if !ok {
		return flow{}, false
	}
	head, protocol, request, reply := ipHead(p), byte(icmp6), byte(header.ICMPv6EchoRequest), byte(header.ICMPv6EchoReply)
	is := p[6]
	if dst.Is4() {
		protocol, request, reply, is = icmp4, byte(header.ICMPv4Echo), byte(header.ICMPv4EchoReply), p[9]
		if fragment(p) {
			return flow{}, false
		}
	}
	if answer {
		src, dst, request = dst, src, reply
	}
	if is != protocol || len(p) < head+header.ICMPv4MinimumSize || p[head] != request {
		return flow{}, false
	}
	id := binary.BigEndian.Uint16(p[head+4:])
	return flow{protocol, netip.AddrPortFrom(src, id), netip.AddrPortFrom(dst, 0)}, true
}

// payloadOf is what the socket sends: of a ping, all of ICMP's.
func payloadOf(protocol byte, p []byte) []byte {
	head := ipHead(p)
	if protocol == udpProtocol {
		head += header.UDPMinimumSize
	}
	return p[min(head, len(p)):]
}

// answer has an answer's payload after room, and puts the headers there.
func answer(f flow, b []byte) []byte {
	src, dst := tcpip.AddrFromSlice(f.to.Addr().AsSlice()), tcpip.AddrFromSlice(f.from.Addr().AsSlice())
	start := room
	switch f.protocol {
	case udpProtocol:
		start -= header.UDPMinimumSize
		u := header.UDP(b[start:])
		size := uint16(len(u))
		u.Encode(&header.UDPFields{SrcPort: f.to.Port(), DstPort: f.from.Port(), Length: size})
		sum := ^checksum.Checksum(u, header.PseudoHeaderChecksum(header.UDPProtocolNumber, src, dst, size))
		if sum == 0 {
			sum = 0xffff // 0 is none
		}
		u.SetChecksum(sum)
	case icmp4:
		m := header.ICMPv4(b[start:])
		m.SetIdent(f.from.Port())
		m.SetChecksum(header.ICMPv4Checksum(m, 0))
	case icmp6:
		m := header.ICMPv6(b[start:])
		m.SetIdent(f.from.Port())
		m.SetChecksum(header.ICMPv6Checksum(header.ICMPv6ChecksumParams{Header: m, Src: src, Dst: dst}))
	}
	size := len(b) - start
	if f.to.Addr().Is4() {
		start -= header.IPv4MinimumSize
		ip := header.IPv4(b[start:])
		ip.Encode(&header.IPv4Fields{TotalLength: uint16(len(ip)), TTL: 64, Protocol: f.protocol, SrcAddr: src, DstAddr: dst})
		ip.SetChecksum(^ip.CalculateChecksum())
	} else {
		start -= header.IPv6MinimumSize
		header.IPv6(b[start:]).Encode(&header.IPv6Fields{PayloadLength: uint16(size), TransportProtocol: tcpip.TransportProtocolNumber(f.protocol), HopLimit: 64, SrcAddr: src, DstAddr: dst})
	}
	return b[start:]
}
