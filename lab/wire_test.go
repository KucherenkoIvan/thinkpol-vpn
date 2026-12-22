//go:build lab

package lab_test

import (
	"cmp"
	"encoding/binary"
	"net/netip"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// tcpStream is what one end of a TCP connection sent, read from a router's
// capture up to the first byte the capture lacks.
type tcpStream struct {
	srcPort, dstPort uint16
	data             []byte
	arrived          []arrival
}

// arrival: every byte before end had crossed the router by at.
type arrival struct {
	end int
	at  time.Time
}

// by is when the stream's first n bytes had all crossed.
func (s tcpStream) by(n int) time.Time {
	i, _ := slices.BinarySearchFunc(s.arrived, n, func(a arrival, n int) int { return cmp.Compare(a.end, n) })
	return s.arrived[i].at
}

// tcpStreams are what the node at src sent the one at dst in packets, a
// router's capture, a stream for each connection whose SYN is in it.
func tcpStreams(packets []lab.Packet, src, dst netip.Addr) []tcpStream {
	type segment struct {
		at   uint32 // from the connection's first byte
		data []byte
		time time.Time
	}
	flows := map[[2]uint16][]segment{}
	first := map[[2]uint16]uint32{}
	var order [][2]uint16
	for _, p := range packets {
		if !p.Outgoing || p.Proto != lab.ProtoTCP || p.Src != src || p.Dst != dst {
			continue
		}
		h := tcpHeader(p)
		flow, seq := [2]uint16{p.SrcPort, p.DstPort}, binary.BigEndian.Uint32(h[4:])
		if h[13]&tcpSYN != 0 {
			if _, ok := first[flow]; !ok {
				order = append(order, flow)
			}
			first[flow] = seq + 1
			continue
		}
		if start, ok := first[flow]; ok && len(p.Payload) > 0 {
			flows[flow] = append(flows[flow], segment{seq - start, p.Payload, p.Time})
		}
	}
	var out []tcpStream
	for _, flow := range order {
		segs := flows[flow]
		slices.SortStableFunc(segs, func(a, b segment) int { return cmp.Compare(a.at, b.at) })
		s := tcpStream{srcPort: flow[0], dstPort: flow[1]}
		var latest time.Time
		for _, g := range segs {
			at := uint32(len(s.data))
			if g.at > at {
				break
			}
			if end := g.at + uint32(len(g.data)); end > at {
				if g.time.After(latest) {
					latest = g.time
				}
				s.data = append(s.data, g.data[at-g.at:]...)
				s.arrived = append(s.arrived, arrival{len(s.data), latest})
			}
		}
		out = append(out, s)
	}
	return out
}

const (
	tcpFIN = 0x01
	tcpSYN = 0x02
	tcpRST = 0x04
)

// tcpHeader is p's TCP header and what follows it.
func tcpHeader(p lab.Packet) []byte {
	if p.Src.Is4() {
		return p.IP[int(p.IP[0]&0x0f)*4:]
	}
	return p.IP[40:]
}

// message is one TLS record or one datagram, with its size on the wire and
// when it had crossed the router.
type message struct {
	size int
	at   time.Time
}

// appRecords are the TLS application-data records the node at src sent the
// one at dst in packets, a router's capture, in each connection's order.
func appRecords(packets []lab.Packet, src, dst netip.Addr) (records []message) {
	for _, s := range tcpStreams(packets, src, dst) {
		for at := 0; len(s.data)-at >= 5; {
			n := 5 + int(binary.BigEndian.Uint16(s.data[at+3:]))
			if n > len(s.data)-at {
				break
			}
			if s.data[at] == 23 {
				records = append(records, message{n, s.by(at + n)})
			}
			at += n
		}
	}
	return records
}

// recordSizes are appRecords' sizes.
func recordSizes(packets []lab.Packet, src, dst netip.Addr) (sizes []int) {
	for _, r := range appRecords(packets, src, dst) {
		sizes = append(sizes, r.size)
	}
	return sizes
}
