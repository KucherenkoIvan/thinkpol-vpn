//go:build !windows

package ipstack

import (
	"net/netip"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
)

// payloadOf is what the socket sends: of a ping, all of ICMP's.
func payloadOf(protocol byte, p []byte) []byte {
	head := packet.HeadOf(p)
	if protocol == packet.UDP {
		head += header.UDPMinimumSize
	}
	return p[min(head, len(p)):]
}

// answer has an answer's payload after room, and puts the headers there.
func answer(f packet.Flow, b []byte) []byte {
	src, dst := tcpip.AddrFromSlice(f.To.Addr().AsSlice()), tcpip.AddrFromSlice(f.From.Addr().AsSlice())
	start := room
	switch f.Protocol {
	case packet.UDP:
		start -= header.UDPMinimumSize
		u := header.UDP(b[start:])
		size := uint16(len(u))
		u.Encode(&header.UDPFields{SrcPort: f.To.Port(), DstPort: f.From.Port(), Length: size})
		sum := ^checksum.Checksum(u, header.PseudoHeaderChecksum(header.UDPProtocolNumber, src, dst, size))
		if sum == 0 {
			sum = 0xffff // 0 is none
		}
		u.SetChecksum(sum)
	case packet.ICMP4:
		m := header.ICMPv4(b[start:])
		m.SetIdent(f.From.Port())
		m.SetChecksum(header.ICMPv4Checksum(m, 0))
	case packet.ICMP6:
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
	from, to, ok := packet.Addresses(p)
	if !ok || to.IsMulticast() || to == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return nil
	}
	protocol, asked := p[6], header.IPv6MinimumMTU-room
	if to.Is4() {
		protocol, asked = p[9], header.IPv4MinimumProcessableDatagramSize-room
	}
	if _, ping := packet.PingOf(p, false); !ping && (protocol == packet.ICMP4 || protocol == packet.ICMP6) {
		return nil
	}
	b := make([]byte, room, room+header.ICMPv6DstUnreachableMinimumSize+asked)
	of := packet.Flow{Protocol: packet.ICMP6, From: netip.AddrPortFrom(from, 0), To: netip.AddrPortFrom(to, 0)}
	m := [header.ICMPv6DstUnreachableMinimumSize]byte{byte(header.ICMPv6DstUnreachable), byte(header.ICMPv6NetworkUnreachable)}
	if to.Is4() {
		of.Protocol = packet.ICMP4
		m[0], m[1] = byte(header.ICMPv4DstUnreachable), byte(header.ICMPv4HostUnreachable)
	}
	return answer(of, append(append(b, m[:]...), p[:min(len(p), asked)]...))
}
