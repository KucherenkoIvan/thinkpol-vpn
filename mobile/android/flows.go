package android

import (
	"net/netip"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
)

const (
	// maxFlows is some 600 KB.
	maxFlows = 4096
	askAgain = time.Second
)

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
	known  map[ipstack.Flow]verdict
}

type verdict struct {
	pass  bool
	asked time.Time
}

func (f *flows) pass(packet []byte) bool {
	of, flags, ok := ipstack.FlowOf(packet)
	if !ok {
		return false
	}
	if flags == ipstack.SYN|ipstack.ACK {
		return true
	}
	to := of.To
	if of.Protocol == ipstack.UDP {
		of.To = netip.AddrPort{} // a socket may send to hundreds
	}
	v, known := f.known[of]
	if known && flags != ipstack.SYN && (of.Protocol == ipstack.TCP && v.pass || time.Since(v.asked) < askAgain) {
		return v.pass
	}
	if f.known == nil || len(f.known) >= maxFlows {
		f.known = map[ipstack.Flow]verdict{}
	}
	v = verdict{f.covers(of.Protocol, of.From, to), time.Now()}
	f.known[of] = v
	return v.pass
}
