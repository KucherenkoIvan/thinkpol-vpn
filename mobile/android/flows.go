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

// flow is a connection, or all that leaves one UDP port; from is the sender's end.
type flow struct {
	protocol byte
	from, to netip.AddrPort
}

// flows drops what an app outside the VPN sends into it, by binding to its interface. Android
// knows whose a socket is but takes long to say it, so each flow is asked for once: a TCP one
// as it opens, for its ports may have been another app's before, and one of UDP, which
// doesn't open, once in askAgain. A refusal holds no longer: Android may not know of the VPN
// yet when its first packets come. One goroutine reads the TUN.
//
// Android names nobody for some traffic that is on the list's side. The answer to a
// connection made to the phone has nothing of an app's in it: it passes, and what follows is
// asked for. The rest is dropped:
//   - pings, and whatever else isn't TCP or UDP;
//   - a datagram larger than the MTU, which comes in fragments;
//   - the last datagram of a socket that is closed at once;
//   - TCP of a socket bound to the interface by its name;
//   - Android's own lookups with a private DNS provider set by name in its settings: with it,
//     the apps on the list resolve nothing. Its "Automatic" works.
type flows struct {
	covers func(protocol byte, from, to netip.AddrPort) bool
	known  map[flow]verdict
}

type verdict struct {
	pass  bool
	asked time.Time
}

func (f *flows) pass(packet []byte) bool {
	of, flags, ok := flowOf(packet)
	if !ok {
		return false
	}
	if flags == syn|ack {
		return true
	}
	to := of.to
	if of.protocol == udpProtocol {
		of.to = netip.AddrPort{} // a socket may send to hundreds
	}
	v, known := f.known[of]
	if known && flags != syn && (of.protocol == tcpProtocol && v.pass || time.Since(v.asked) < askAgain) {
		return v.pass
	}
	if f.known == nil || len(f.known) >= maxFlows {
		f.known = map[flow]verdict{}
	}
	v = verdict{f.covers(of.protocol, of.from, to), time.Now()}
	f.known[of] = v
	return v.pass
}

const syn, ack = 0x02, 0x10

// flowOf is not ok for what has no ports. flags are TCP's syn and ack.
func flowOf(p []byte) (f flow, flags byte, ok bool) {
	src, dst, ok := addresses(p)
	if !ok {
		return flow{}, 0, false
	}
	head, protocol := ipHead(p), p[6]
	if dst.Is4() {
		if fragment(p) {
			return flow{}, 0, false
		}
		protocol = p[9]
	}
	if protocol != tcpProtocol && protocol != udpProtocol || len(p) < head+4 {
		return flow{}, 0, false
	}
	if protocol == tcpProtocol && len(p) > head+13 {
		flags = p[head+13] & (syn | ack)
	}
	at := func(i int) uint16 { return binary.BigEndian.Uint16(p[head+i:]) }
	return flow{protocol, netip.AddrPortFrom(src, at(0)), netip.AddrPortFrom(dst, at(2))}, flags, true
}

// ipHead is where the IP header ends.
func ipHead(p []byte) int {
	if p[0]>>4 == 4 {
		return int(p[0]&15) * 4
	}
	return 40
}

// fragment is whether an IPv4 packet is one.
func fragment(p []byte) bool { return binary.BigEndian.Uint16(p[6:])&0x3fff != 0 }
