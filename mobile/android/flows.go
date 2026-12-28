package android

import (
	"encoding/binary"
	"net/netip"
	"time"
)

const (
	tcpProtocol, udpProtocol = 6, 17

	// maxFlows is some 600 KB.
	maxFlows = 4096
	askAgain = time.Second
)

// flow is a connection, or what one UDP socket exchanges with one address; from is the
// sender's end.
type flow struct {
	protocol byte
	from, to netip.AddrPort
}

// flows drops what an app outside the VPN sends into it, by binding to its interface. Android
// knows whose a socket is but takes long to say it, so each flow is asked for once: a TCP one
// as it opens, for its ports may have been another app's before, and one of UDP, which
// doesn't open, once in askAgain. A refusal holds no longer: Android may not know of the VPN
// yet when its first packets come. Nobody can be asked for anything but TCP and UDP, such as
// a ping, nor for a fragment, so none passes. One goroutine reads the TUN.
type flows struct {
	covers func(protocol byte, from, to netip.AddrPort) bool
	known  map[flow]verdict
}

type verdict struct {
	pass  bool
	asked time.Time
}

func (f *flows) pass(packet []byte) bool {
	of, opens, ok := flowOf(packet)
	if !ok {
		return false
	}
	v, known := f.known[of]
	if known && !opens && (of.protocol == tcpProtocol && v.pass || time.Since(v.asked) < askAgain) {
		return v.pass
	}
	if f.known == nil || len(f.known) >= maxFlows {
		f.known = map[flow]verdict{}
	}
	v = verdict{f.covers(of.protocol, of.from, of.to), time.Now()}
	f.known[of] = v
	return v.pass
}

// flowOf is not ok for what has no ports. opens is a TCP connection's first packet.
func flowOf(p []byte) (f flow, opens, ok bool) {
	src, dst, ok := addresses(p)
	if !ok {
		return flow{}, false, false
	}
	head, protocol := 40, p[6]
	if dst.Is4() {
		head, protocol = int(p[0]&15)*4, p[9]
		if binary.BigEndian.Uint16(p[6:])&0x3fff != 0 {
			return flow{}, false, false // a fragment
		}
	}
	if protocol != tcpProtocol && protocol != udpProtocol || len(p) < head+4 {
		return flow{}, false, false
	}
	const syn, ack = 0x02, 0x10
	opens = protocol == tcpProtocol && len(p) > head+13 && p[head+13]&(syn|ack) == syn
	at := func(i int) uint16 { return binary.BigEndian.Uint16(p[head+i:]) }
	return flow{protocol, netip.AddrPortFrom(src, at(0)), netip.AddrPortFrom(dst, at(2))}, opens, true
}
