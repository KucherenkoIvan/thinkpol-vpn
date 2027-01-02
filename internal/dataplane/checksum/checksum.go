// Package checksum recomputes IP and transport checksums of packets that the router changes
// or reflects back to the TUN (macOS local overlay traffic).
package checksum

import (
	"encoding/binary"
	"net/netip"
)

const (
	protoICMP   = 1
	protoTCP    = 6
	protoUDP    = 17
	protoICMPv6 = 58

	extHopByHop = 0
	extRouting  = 43
	extFragment = 44
	extDest     = 60

	maxIPv6Ext = 8
)

// Fix always fixes the IPv4 header checksum. It leaves the transport checksum of
// fragments and unknown protocols alone.
func Fix(p []byte) {
	if len(p) == 0 {
		return
	}
	switch p[0] >> 4 {
	case 4:
		fixIPv4(p)
	case 6:
		fixIPv6(p)
	}
}

// SetSource puts src, of p's family, in as p's sender. The first piece of a long IPv4 packet,
// whose transport checksum is over the whole of it, keeps one that is right.
func SetSource(p []byte, src netip.Addr) {
	var at, body []byte
	var sum int
	is4 := src.Is4()
	if is4 {
		at, body, sum = p[12:16], p[int(p[0]&15)*4:], csumAt(p[9])
		if p[9] == protoICMP || binary.BigEndian.Uint16(p[6:])&0x1fff != 0 {
			sum = -1 // ICMP's isn't over the addresses, and a later piece has none
		}
	} else if at, body, sum = p[8:24], p[40:], csumAt(p[6]); p[6] == protoICMPv6 {
		sum = 2
	}
	was := ones(0, at)
	copy(at, src.AsSlice())
	if is4 {
		putHeader(p[10:12], p[:len(p)-len(body)])
	}
	if sum < 0 || len(body) < sum+2 {
		return
	}
	field := body[sum : sum+2]
	old, isUDP := binary.BigEndian.Uint16(field), sum == csumAt(protoUDP)
	if isUDP && old == 0 {
		return // the sender made none
	}
	now := ^ones(uint32(^old)+uint32(^was)+uint32(ones(0, at)), nil)
	if isUDP && now == 0 {
		now = 0xffff
	}
	binary.BigEndian.PutUint16(field, now)
}

func fixIPv4(p []byte) {
	if len(p) < 20 {
		return
	}
	hl := int(p[0]&0x0f) * 4
	if hl < 20 || hl > len(p) {
		return
	}
	total := int(binary.BigEndian.Uint16(p[2:4]))
	if total < hl || total > len(p) {
		return
	}
	p = p[:total]
	if ipv4Fragmented(p) {
		putHeader(p[10:12], p[:hl])
		return
	}
	putHeader(p[10:12], p[:hl])
	body := p[hl:]
	switch p[9] {
	case protoTCP, protoUDP:
		putTCPUDP(p[12:16], p[16:20], p[9], body)
	case protoICMP:
		putICMP(body)
	}
}

func ipv4Fragmented(p []byte) bool {
	if len(p) < 8 {
		return false
	}
	off := (int(p[6]&0x1f) << 8) | int(p[7])
	return off != 0 || p[6]&0x20 != 0
}

func fixIPv6(p []byte) {
	if len(p) < 40 {
		return
	}
	payload := int(binary.BigEndian.Uint16(p[4:6]))
	end := 40 + payload
	if end > len(p) {
		return
	}
	p = p[:end]
	if ipv6HasFragment(p) {
		return
	}
	off, proto, ok := ipv6Transport(p)
	if !ok {
		return
	}
	body := p[off:]
	src, dst := p[8:24], p[24:40]
	switch proto {
	case protoTCP, protoUDP:
		putTCPUDPv6(src, dst, proto, body)
	case protoICMPv6:
		putICMPv6(src, dst, body)
	}
}

func ipv6HasFragment(p []byte) bool {
	proto := p[6]
	off := 40
	for n := 0; n < maxIPv6Ext; n++ {
		switch proto {
		case protoTCP, protoUDP, protoICMPv6:
			return false
		case extFragment:
			return true
		case extHopByHop, extRouting, extDest:
			if len(p) < off+2 {
				return false
			}
			next := p[off]
			extLen := (int(p[off+1]) + 1) * 8
			if extLen < 8 || len(p) < off+extLen {
				return false
			}
			proto = next
			off += extLen
		default:
			return false
		}
	}
	return false
}

func ipv6Transport(p []byte) (off int, proto byte, ok bool) {
	if len(p) < 40 {
		return 0, 0, false
	}
	proto = p[6]
	off = 40
	for n := 0; n < maxIPv6Ext; n++ {
		switch proto {
		case protoTCP, protoUDP, protoICMPv6:
			return off, proto, true
		case extFragment:
			return 0, 0, false
		case extHopByHop, extRouting, extDest:
			if len(p) < off+2 {
				return 0, 0, false
			}
			next := p[off]
			extLen := (int(p[off+1]) + 1) * 8
			if extLen < 8 || len(p) < off+extLen {
				return 0, 0, false
			}
			proto = next
			off += extLen
		default:
			return 0, 0, false
		}
	}
	return 0, 0, false
}

func putHeader(at []byte, hdr []byte) {
	at[0], at[1] = 0, 0
	binary.BigEndian.PutUint16(at, ^ones(0, hdr))
}

func putICMP(msg []byte) {
	if len(msg) < 4 {
		return
	}
	msg[2], msg[3] = 0, 0
	binary.BigEndian.PutUint16(msg[2:], ^ones(0, msg))
}

func putTCPUDP(src4, dst4 []byte, proto byte, body []byte) {
	if csumAt(proto) < 0 || len(body) < minBody(proto) {
		return
	}
	at := csumAt(proto)
	body[at], body[at+1] = 0, 0
	pseudo := append(append([]byte{}, src4...), dst4...)
	pseudo = append(pseudo, 0, proto, byte(len(body)>>8), byte(len(body)))
	putTransport(at, proto, pseudo, body)
}

func putTCPUDPv6(src, dst []byte, proto byte, body []byte) {
	if csumAt(proto) < 0 || len(body) < minBody(proto) {
		return
	}
	at := csumAt(proto)
	body[at], body[at+1] = 0, 0
	pseudo := append(append([]byte{}, src...), dst...)
	pseudo = append(pseudo, byte(len(body)>>24), byte(len(body)>>16), byte(len(body)>>8), byte(len(body)), 0, 0, 0, proto)
	putTransport(at, proto, pseudo, body)
}

func putICMPv6(src, dst []byte, msg []byte) {
	if len(msg) < 4 {
		return
	}
	msg[2], msg[3] = 0, 0
	pseudo := append(append([]byte{}, src...), dst...)
	pseudo = append(pseudo, byte(len(msg)>>24), byte(len(msg)>>16), byte(len(msg)>>8), byte(len(msg)), 0, 0, 0, protoICMPv6)
	c := ^ones(uint32(ones(0, pseudo)), msg)
	binary.BigEndian.PutUint16(msg[2:], c)
}

func putTransport(at int, proto byte, pseudo, body []byte) {
	c := ^ones(uint32(ones(0, pseudo)), body)
	if proto == protoUDP && c == 0 {
		c = 0xffff
	}
	binary.BigEndian.PutUint16(body[at:], c)
}

func csumAt(proto byte) int {
	switch proto {
	case protoTCP:
		return 16
	case protoUDP, protoICMP, protoICMPv6:
		return 6
	default:
		return -1
	}
}

func minBody(proto byte) int {
	switch proto {
	case protoTCP:
		return 20
	case protoUDP:
		return 8
	case protoICMP, protoICMPv6:
		return 8
	default:
		return 0
	}
}

func ones(acc uint32, b []byte) uint16 {
	for len(b) >= 2 {
		acc += uint32(binary.BigEndian.Uint16(b))
		b = b[2:]
	}
	if len(b) == 1 {
		acc += uint32(b[0]) << 8
	}
	for acc>>16 != 0 {
		acc = acc&0xffff + acc>>16
	}
	return uint16(acc)
}
