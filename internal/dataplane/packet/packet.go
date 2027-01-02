// Package packet reads the headers of an IP packet: whose it is, and of which connection.
package packet

import (
	"encoding/binary"
	"net/netip"
)

const (
	TCP, UDP     = 6, 17
	ICMP4, ICMP6 = 1, 58

	SYN, ACK = 0x02, 0x10
)

// Flow is a connection, or all that leaves one UDP port; From is the sender's end. A ping's
// has the identifier for From's port.
type Flow struct {
	Protocol byte
	From, To netip.AddrPort
}

func Addresses(p []byte) (src, dst netip.Addr, ok bool) {
	switch {
	case len(p) >= 20 && p[0]>>4 == 4:
		return netip.AddrFrom4([4]byte(p[12:16])), netip.AddrFrom4([4]byte(p[16:20])), true
	case len(p) >= 40 && p[0]>>4 == 6:
		return netip.AddrFrom16([16]byte(p[8:24])), netip.AddrFrom16([16]byte(p[24:40])), true
	}
	return netip.Addr{}, netip.Addr{}, false
}

// FlowOf is not ok for what has no ports. flags are TCP's SYN and ACK.
func FlowOf(p []byte) (f Flow, flags byte, ok bool) {
	src, dst, ok := Addresses(p)
	if !ok {
		return Flow{}, 0, false
	}
	head, protocol := HeadOf(p), p[6]
	if dst.Is4() {
		if Fragment(p) {
			return Flow{}, 0, false
		}
		protocol = p[9]
	}
	if protocol != TCP && protocol != UDP || len(p) < head+4 {
		return Flow{}, 0, false
	}
	if protocol == TCP && len(p) > head+13 {
		flags = p[head+13] & (SYN | ACK)
	}
	at := func(i int) uint16 { return binary.BigEndian.Uint16(p[head+i:]) }
	return Flow{protocol, netip.AddrPortFrom(src, at(0)), netip.AddrPortFrom(dst, at(2))}, flags, true
}

// HeadOf is where the IP header ends.
func HeadOf(p []byte) int {
	if p[0]>>4 == 4 {
		return int(p[0]&15) * 4
	}
	return 40
}

// Fragment is whether an IPv4 packet is a piece of a longer one.
func Fragment(p []byte) bool { return binary.BigEndian.Uint16(p[6:])&0x3fff != 0 }

// PingOf is an echo request's flow, from its identifier, or that of the request that p answers.
func PingOf(p []byte, answer bool) (Flow, bool) {
	src, dst, ok := Addresses(p)
	if !ok {
		return Flow{}, false
	}
	head, protocol, request, reply := HeadOf(p), byte(ICMP6), byte(128), byte(129)
	is := p[6]
	if dst.Is4() {
		protocol, request, reply, is = ICMP4, 8, 0, p[9]
		if Fragment(p) {
			return Flow{}, false
		}
	}
	if answer {
		src, dst, request = dst, src, reply
	}
	if is != protocol || len(p) < head+8 || p[head] != request {
		return Flow{}, false
	}
	id := binary.BigEndian.Uint16(p[head+4:])
	return Flow{protocol, netip.AddrPortFrom(src, id), netip.AddrPortFrom(dst, 0)}, true
}
