package censor

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"slices"
	"testing"
)

func udpPacket(src, dst netip.Addr, sport, dport uint16, payload []byte) *Packet {
	return &Packet{Src: src, Dst: dst, Proto: ProtoUDP, SrcPort: sport, DstPort: dport, Payload: payload}
}

func TestDecodePacket(t *testing.T) {
	src, dst := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("198.51.100.2")
	payload := []byte("censored")

	udp := make([]byte, 20+8+len(payload))
	udp[0] = 0x45
	binary.BigEndian.PutUint16(udp[2:], uint16(len(udp)))
	udp[8], udp[9] = 64, byte(ProtoUDP)
	copy(udp[12:], src.AsSlice())
	copy(udp[16:], dst.AsSlice())
	binary.BigEndian.PutUint16(udp[20:], 40000)
	binary.BigEndian.PutUint16(udp[22:], 4500)
	copy(udp[28:], payload)

	p, ok := decodePacket(udp)
	if !ok {
		t.Fatal("udp not decoded")
	}
	if p.Src != src || p.Dst != dst || p.Proto != ProtoUDP || p.SrcPort != 40000 || p.DstPort != 4500 || !bytes.Equal(p.Payload, payload) {
		t.Errorf("decoded %+v", p)
	}

	// TCP: ports, flags and the payload behind the header.
	tcp := make([]byte, 20+20+4)
	tcp[0] = 0x45
	binary.BigEndian.PutUint16(tcp[2:], uint16(len(tcp)))
	tcp[9] = byte(ProtoTCP)
	copy(tcp[12:], dst.AsSlice())
	copy(tcp[16:], src.AsSlice())
	binary.BigEndian.PutUint16(tcp[20:], 443)
	binary.BigEndian.PutUint16(tcp[22:], 5000)
	binary.BigEndian.PutUint32(tcp[24:], 7)
	binary.BigEndian.PutUint32(tcp[28:], 8)
	tcp[32] = 5 << 4
	tcp[33] = Ack | Psh
	copy(tcp[40:], "abcd")

	p, ok = decodePacket(tcp)
	if !ok {
		t.Fatal("tcp not decoded")
	}
	if p.Proto != ProtoTCP || p.SrcPort != 443 || p.DstPort != 5000 || p.Seq != 7 || p.Ack != 8 || p.Flags != Ack|Psh || string(p.Payload) != "abcd" {
		t.Errorf("decoded %+v", p)
	}

	// A later fragment has no ports to judge: not decodable, accepted.
	frag := append([]byte(nil), udp[:28]...)
	binary.BigEndian.PutUint16(frag[6:], 0x2000|1) // more fragments, offset 1
	if _, ok := decodePacket(frag); ok {
		t.Error("a later fragment decoded")
	}

	if _, ok := decodePacket([]byte{0x01, 0x02, 0x03}); ok {
		t.Error("junk decoded")
	}

	tcpBad := make([]byte, 20+20)
	tcpBad[0] = 0x45
	binary.BigEndian.PutUint16(tcpBad[2:], uint16(len(tcpBad)))
	tcpBad[9] = byte(ProtoTCP)
	tcpBad[32] = 15 << 4 // data offset past the segment
	if _, ok := decodePacket(tcpBad); ok {
		t.Error("tcp with bad data offset decoded")
	}
}

func TestDecodePacketIPv6ThroughExtensions(t *testing.T) {
	src := netip.MustParseAddr("2001:db8::1")
	dst := netip.MustParseAddr("2001:db8::2")
	ip := make([]byte, 40+8+8+8+3) // IPv6, hop-by-hop, fragment, UDP
	ip[0] = 0x60
	binary.BigEndian.PutUint16(ip[4:], uint16(8+8+8+3))
	ip[6] = 0 // the hop-by-hop header comes first
	copy(ip[8:], src.AsSlice())
	copy(ip[24:], dst.AsSlice())
	ip[40], ip[41] = 44, 0 // hop-by-hop: 8 bytes, then the fragment header
	ip[48] = byte(ProtoUDP)
	binary.BigEndian.PutUint16(ip[50:], 0) // offset 0: a first fragment
	binary.BigEndian.PutUint16(ip[56:], 1234)
	binary.BigEndian.PutUint16(ip[58:], 9999)
	copy(ip[64:], "abc")

	p, ok := decodePacket(ip)
	if !ok {
		t.Fatal("ipv6 not decoded")
	}
	if p.Proto != ProtoUDP || p.SrcPort != 1234 || p.DstPort != 9999 || string(p.Payload) != "abc" {
		t.Errorf("decoded %+v", p)
	}
}

// TestIsFragment covers both families: every fragment, first or later, is
// one, whatever headers precede the IPv6 fragment header; DF is not.
func TestIsFragment(t *testing.T) {
	v4 := func(fragField uint16) []byte {
		ip := make([]byte, 20+8)
		ip[0] = 0x45
		binary.BigEndian.PutUint16(ip[2:], uint16(len(ip)))
		binary.BigEndian.PutUint16(ip[6:], fragField)
		ip[9] = byte(ProtoUDP)
		return ip
	}
	// v6 builds an IPv6 packet whose header chain is hops (each an 8-byte
	// extension header of that type) and then UDP.
	v6 := func(fragOffset uint16, hops ...byte) []byte {
		ip := make([]byte, 40+8*len(hops)+8)
		ip[0] = 0x60
		binary.BigEndian.PutUint16(ip[4:], uint16(len(ip)-40))
		next := byte(ProtoUDP)
		if len(hops) > 0 {
			next = hops[0]
		}
		ip[6] = next
		for i, h := range hops {
			ext := ip[40+8*i:]
			ext[0] = byte(ProtoUDP)
			if i+1 < len(hops) {
				ext[0] = hops[i+1]
			}
			if h == 44 {
				binary.BigEndian.PutUint16(ext[2:], fragOffset<<3)
			}
		}
		return ip
	}
	for _, c := range []struct {
		name string
		ip   []byte
		want bool
	}{
		{"ipv4 whole", v4(0), false},
		{"ipv4 DF", v4(0x4000), false},
		{"ipv4 first fragment", v4(0x2000), true},
		{"ipv4 later fragment", v4(185), true},
		{"ipv4 last fragment", v4(370), true},
		{"ipv6 whole", v6(0), false},
		{"ipv6 first fragment", v6(0, 44), true},
		{"ipv6 later fragment", v6(181, 44), true},
		{"ipv6 later fragment behind hop-by-hop", v6(181, 0, 44), true},
		{"ipv6 destination options only", v6(0, 60), false},
		{"ipv6 later fragment behind AH", v6(181, 51, 44), true},
		{"ipv6 first fragment behind AH and routing", v6(0, 51, 43, 44), true},
		{"ipv6 AH only", v6(0, 51), false},
		{"junk", []byte{0x01}, false},
	} {
		if got := isFragment(c.ip); got != c.want {
			t.Errorf("%s: isFragment = %v, want %v", c.name, got, c.want)
		}
	}
}

func tcpPacket(src, dst netip.Addr, sport, dport uint16, seq, ack uint32, flags uint8, payload []byte) *Packet {
	return &Packet{Src: src, Dst: dst, Proto: ProtoTCP, SrcPort: sport, DstPort: dport, Seq: seq, Ack: ack, Flags: flags, Payload: payload}
}

// TestDecodePacketChecksum flags a TCP or UDP checksum the receiver
// rejects, both families: a valid one passes, one changed byte fails, and a
// UDP datagram without a checksum passes over IPv4 only.
func TestDecodePacketChecksum(t *testing.T) {
	for _, pair := range [][2]string{{"192.0.2.1", "198.51.100.2"}, {"2001:db8::1", "2001:db8::2"}} {
		src, dst := netip.MustParseAddr(pair[0]), netip.MustParseAddr(pair[1])
		seg := make([]byte, 20, 20+5)
		binary.BigEndian.PutUint16(seg, 40000)
		binary.BigEndian.PutUint16(seg[2:], 443)
		seg[12], seg[13] = 5<<4, Ack|Psh
		seg = append(seg, "hello"...)
		b := buildTCP4(src, dst, seg)
		if src.Is6() {
			b = buildTCP6(src, dst, seg)
		}
		if p, ok := decodePacket(b); !ok || p.BadChecksum {
			t.Errorf("%s: a valid TCP checksum: ok=%v %+v", src, ok, p)
		}
		b[len(b)-1] ^= 1
		if p, ok := decodePacket(b); !ok || !p.BadChecksum {
			t.Errorf("%s: one changed byte: ok=%v %+v", src, ok, p)
		}

		udp := []byte{0x9c, 0x40, 0x11, 0x94, 0, 13, 0, 0, 'h', 'e', 'l', 'l', 'o'}
		var ipb []byte
		if src.Is4() {
			ipb = make([]byte, 20)
			ipb[0] = 0x45
			binary.BigEndian.PutUint16(ipb[2:], uint16(20+len(udp)))
			ipb[9] = byte(ProtoUDP)
			copy(ipb[12:], src.AsSlice())
			copy(ipb[16:], dst.AsSlice())
		} else {
			ipb = make([]byte, 40)
			ipb[0] = 0x60
			binary.BigEndian.PutUint16(ipb[4:], uint16(len(udp)))
			ipb[6] = byte(ProtoUDP)
			copy(ipb[8:], src.AsSlice())
			copy(ipb[24:], dst.AsSlice())
		}
		p, ok := decodePacket(append(ipb, udp...))
		if !ok || p.BadChecksum != src.Is6() {
			t.Errorf("%s: UDP without a checksum: ok=%v bad=%v, want bad only over IPv6", src, ok, p.BadChecksum)
		}
		pseudo := append(append(append([]byte(nil), src.AsSlice()...), dst.AsSlice()...), 0, byte(ProtoUDP), 0, byte(len(udp)))
		binary.BigEndian.PutUint16(udp[6:], checksum(append(pseudo, udp...)))
		if p, ok := decodePacket(append(ipb, udp...)); !ok || p.BadChecksum {
			t.Errorf("%s: a valid UDP checksum: ok=%v %+v", src, ok, p)
		}
		udp[len(udp)-1] ^= 1
		if p, ok := decodePacket(append(ipb, udp...)); !ok || !p.BadChecksum {
			t.Errorf("%s: a UDP datagram with one changed byte: ok=%v %+v", src, ok, p)
		}
	}
}

// TestTCPTimestamp: the timestamp option's TSval is read past no-ops and
// other options, as Linux lays them out; a header without one, or whose
// options end or break before it, has none.
func TestTCPTimestamp(t *testing.T) {
	ts := []byte{8, 10, 0x01, 0x02, 0x03, 0x04, 0, 0, 0, 9}
	for _, c := range []struct {
		name string
		opts []byte
		want uint32
		ok   bool
	}{
		{"an ack's", slices.Concat([]byte{1, 1}, ts), 0x01020304, true},
		{"a SYN's", slices.Concat([]byte{2, 4, 0x05, 0xb4, 4, 2}, ts, []byte{1, 3, 3, 7}), 0x01020304, true},
		{"none", []byte{2, 4, 0x05, 0xb4, 1, 1, 1, 0}, 0, false},
		{"after the end", slices.Concat([]byte{0, 2}, ts), 0, false},
		{"cut short", ts[:9], 0, false},
		{"a length past the options", []byte{5, 40, 0, 0}, 0, false},
		{"a length under two", slices.Concat([]byte{5, 1}, ts), 0, false},
		{"a timestamp of another length", []byte{8, 6, 1, 2, 3, 4}, 0, false},
	} {
		if got, ok := tcpTimestamp(c.opts); got != c.want || ok != c.ok {
			t.Errorf("%s: %#x, %v; want %#x, %v", c.name, got, ok, c.want, c.ok)
		}
	}
	// Through decodePacket: the option sits in the header, not the payload.
	src, dst := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("198.51.100.2")
	seg := make([]byte, 20, 20+12+2)
	seg[12], seg[13] = 8<<4, Ack
	seg = append(append(append(seg, 1, 1), ts...), "hi"...)
	if p, ok := decodePacket(buildTCP4(src, dst, seg)); !ok || !p.HasTS || p.TSval != 0x01020304 || string(p.Payload) != "hi" {
		t.Errorf("decoded %+v, %v", p, ok)
	}
}
