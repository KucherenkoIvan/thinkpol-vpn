//go:build !windows

package ipstack

import (
	"encoding/binary"
	"net/netip"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"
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
		if fragment(p) {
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
	return header.IPv6MinimumSize
}

// fragment is whether an IPv4 packet is one.
func fragment(p []byte) bool { return binary.BigEndian.Uint16(p[6:])&0x3fff != 0 }

// PingOf is an echo request's flow, from its identifier, or that of the request that p answers.
func PingOf(p []byte, answer bool) (Flow, bool) {
	src, dst, ok := Addresses(p)
	if !ok {
		return Flow{}, false
	}
	head, protocol, request, reply := HeadOf(p), byte(ICMP6), byte(header.ICMPv6EchoRequest), byte(header.ICMPv6EchoReply)
	is := p[6]
	if dst.Is4() {
		protocol, request, reply, is = ICMP4, byte(header.ICMPv4Echo), byte(header.ICMPv4EchoReply), p[9]
		if fragment(p) {
			return Flow{}, false
		}
	}
	if answer {
		src, dst, request = dst, src, reply
	}
	if is != protocol || len(p) < head+header.ICMPv4MinimumSize || p[head] != request {
		return Flow{}, false
	}
	id := binary.BigEndian.Uint16(p[head+4:])
	return Flow{protocol, netip.AddrPortFrom(src, id), netip.AddrPortFrom(dst, 0)}, true
}

// payloadOf is what the socket sends: of a ping, all of ICMP's.
func payloadOf(protocol byte, p []byte) []byte {
	head := HeadOf(p)
	if protocol == UDP {
		head += header.UDPMinimumSize
	}
	return p[min(head, len(p)):]
}

// answer has an answer's payload after room, and puts the headers there.
func answer(f Flow, b []byte) []byte {
	src, dst := tcpip.AddrFromSlice(f.To.Addr().AsSlice()), tcpip.AddrFromSlice(f.From.Addr().AsSlice())
	start := room
	switch f.Protocol {
	case UDP:
		start -= header.UDPMinimumSize
		u := header.UDP(b[start:])
		size := uint16(len(u))
		u.Encode(&header.UDPFields{SrcPort: f.To.Port(), DstPort: f.From.Port(), Length: size})
		sum := ^checksum.Checksum(u, header.PseudoHeaderChecksum(header.UDPProtocolNumber, src, dst, size))
		if sum == 0 {
			sum = 0xffff // 0 is none
		}
		u.SetChecksum(sum)
	case ICMP4:
		m := header.ICMPv4(b[start:])
		m.SetIdent(f.From.Port())
		m.SetChecksum(header.ICMPv4Checksum(m, 0))
	case ICMP6:
		m := header.ICMPv6(b[start:])
		m.SetIdent(f.From.Port())
		m.SetChecksum(header.ICMPv6Checksum(header.ICMPv6ChecksumParams{Header: m, Src: src, Dst: dst}))
	}
	size := len(b) - start
	if f.To.Addr().Is4() {
		start -= header.IPv4MinimumSize
		ip := header.IPv4(b[start:])
		ip.Encode(&header.IPv4Fields{TotalLength: uint16(len(ip)), TTL: 64, Protocol: f.Protocol, SrcAddr: src, DstAddr: dst})
		ip.SetChecksum(^ip.CalculateChecksum())
	} else {
		start -= header.IPv6MinimumSize
		header.IPv6(b[start:]).Encode(&header.IPv6Fields{PayloadLength: uint16(size), TransportProtocol: tcpip.TransportProtocolNumber(f.Protocol), HopLimit: 64, SrcAddr: src, DstAddr: dst})
	}
	return b[start:]
}

// Unreachable is what the sender of a packet hears where nothing takes it, as if from its
// destination: nil for what nobody is told about.
func Unreachable(p []byte) []byte {
	from, to, ok := Addresses(p)
	if !ok || to.IsMulticast() || to == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return nil
	}
	protocol, asked := p[6], header.IPv6MinimumMTU-room
	if to.Is4() {
		protocol, asked = p[9], header.IPv4MinimumProcessableDatagramSize-room
	}
	if _, ping := PingOf(p, false); !ping && (protocol == ICMP4 || protocol == ICMP6) {
		return nil
	}
	b := make([]byte, room, room+header.ICMPv6DstUnreachableMinimumSize+asked)
	of := Flow{Protocol: ICMP6, From: netip.AddrPortFrom(from, 0), To: netip.AddrPortFrom(to, 0)}
	m := [header.ICMPv6DstUnreachableMinimumSize]byte{byte(header.ICMPv6DstUnreachable), byte(header.ICMPv6NetworkUnreachable)}
	if to.Is4() {
		of.Protocol = ICMP4
		m[0], m[1] = byte(header.ICMPv4DstUnreachable), byte(header.ICMPv4HostUnreachable)
	}
	return answer(of, append(append(b, m[:]...), p[:min(len(p), asked)]...))
}
