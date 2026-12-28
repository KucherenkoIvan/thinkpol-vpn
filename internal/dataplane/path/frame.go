package path

import (
	"encoding/binary"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

type NodeID = transport.NodeID

// Frames are what the path layer puts inside a link's packets. The link
// seals them, so none of this is visible on the wire.
//
//	packet:       kind=6 | hop limit [1] | destination [8] | source [8] | seq [4] | ack [4] | WireGuard message
//	probe, reply: kind=2, 3 | flags [1] | token [8] | seq [4] | ack [4] | map version [8]
//	join:         kind=7 | 0 [17] | seq [4] | ack [4] | an ask, or the answer to one (the join package)
//
// Flags: bit 1, a close notice (a probe the far end obeys by closing the link,
// without a reply); with bit 2 it is a goodbye: the link is suspended, and a close notice
// answers it. Seq and ack are per link and serial numbers (RFC 1982): seq
// starts at random, ack is the newest seq read, 0 before any
// (docs/design/path-liveness.md, "Acks in the frames"). The map version
// (Node.SetVersion) is there always, so a new map changes no frame's size.
//
// A frame of any other kind is dropped, so a kind added later is ignored by
// nodes from before it.
const (
	kindProbe      = 2
	kindProbeReply = 3
	kindPacket     = 6
	kindJoin       = 7

	flagClosing    = 1 << 1
	flagSuspending = 1 << 2

	HeaderSize     = 26
	MaxMessageSize = transport.MaxPacketSize - HeaderSize
	// A loop in the maps' routes drops a packet after at most DefaultHopLimit-1
	// relays.
	DefaultHopLimit = 8

	probeSize = 26

	// Where a frame's seq and ack start; a join frame's are where a packet's are.
	packetSeq = 18
	probeSeq  = 10

	probeVersion = 18

	// A WireGuard keepalive is a data message with no payload. Relays tell it by
	// length alone, and a frame carrying one expects no answer.
	keepaliveSize = 32

	// MinOverlayMTU is the smallest overlay TUN MTU any node runs with:
	// wireguard-go caps padding there, so wgDataLen keys off it.
	MinOverlayMTU = 576
)

type header struct {
	hopLimit uint8
	dst, src NodeID
}

func putHeader(b []byte, h header) {
	b[0] = kindPacket
	b[1] = h.hopLimit
	copy(b[2:10], h.dst[:])
	copy(b[10:18], h.src[:])
}

func parsePacket(f []byte) (header, bool) {
	if f[0] != kindPacket || len(f) <= HeaderSize || f[1] == 0 {
		return header{}, false
	}
	var h header
	h.hopLimit = f[1]
	copy(h.dst[:], f[2:10])
	copy(h.src[:], f[10:18])
	return h, true
}

// A buffer goes back once a link wrote it or WireGuard copied it out.
var bufPool = sync.Pool{New: func() any {
	b := make([]byte, transport.MaxPacketSize)
	return &b
}}

func getBuf() *[]byte {
	b := bufPool.Get().(*[]byte)
	*b = (*b)[:cap(*b)]
	return b
}

func putBuf(b *[]byte) { bufPool.Put(b) }

// Read only to tell what a message is for: the path layer never looks further
// into one.
const (
	wgInitiation = 1
	wgResponse   = 2
	wgCookie     = 3
	wgData       = 4
)

// Path messages travel in packet frames like WireGuard's, along the same routes,
// and are as long as its keepalives:
//
//	type [1] | 0 [3] | token [8] | via [8] | 0 [12]
//
// A probe goes to the frame's destination, which answers it. A relay with no way
// on to the destination sends it back as msgNoWay. One with via set only measures:
// relays don't take it for the way its sender uses, and what comes back goes
// through via, the sender's first hop.
const (
	msgProbe  = 5
	msgAnswer = 6
	msgNoWay  = 7
)

func pathMessage(m []byte) bool {
	return len(m) == keepaliveSize && m[0] >= msgProbe && m[0] <= msgNoWay && m[1] == 0 && m[2] == 0 && m[3] == 0
}

func measuredVia(m []byte) (via NodeID) {
	copy(via[:], m[12:20])
	return via
}

func pathProbe(h header, token uint64, via NodeID) *[]byte {
	b := getBuf()
	f := (*b)[:HeaderSize+keepaliveSize]
	clear(f)
	putHeader(f, h)
	f[HeaderSize] = msgProbe
	binary.BigEndian.PutUint64(f[HeaderSize+4:], token)
	copy(f[HeaderSize+12:], via[:])
	*b = f
	return b
}

// wireguard-go pads plaintext to min(roundup16(len), sender MTU) before
// sealing, so lengths are a multiple of 16 or a capped full MTU of the
// sender's (>= MinOverlayMTU).
func wgDataLen(n int) bool {
	if n < 32 {
		return false
	}
	content := n - 32
	return content%16 == 0 || content >= MinOverlayMTU
}

// wgType returns 0 for a message not shaped like a WireGuard one. The shape is
// no proof: it only keeps plainly malformed junk from counting as a sign of
// life.
func wgType(m []byte) byte {
	if len(m) < 4 || m[1] != 0 || m[2] != 0 || m[3] != 0 {
		return 0
	}
	switch t := m[0]; {
	case t == wgInitiation && len(m) == 148,
		t == wgResponse && len(m) == 92,
		t == wgCookie && len(m) == 64,
		t == wgData && wgDataLen(len(m)):
		return t
	}
	return 0
}

// Told by length alone, which no data message carrying an IP packet has.
func keepalive(m []byte) bool { return len(m) == keepaliveSize }

func wgControlFrame(f []byte) bool {
	if _, ok := parsePacket(f); !ok {
		return false
	}
	switch m := f[HeaderSize:]; wgType(m) {
	case wgInitiation, wgResponse, wgCookie:
		return true
	case wgData:
		return keepalive(m)
	default:
		return pathMessage(m)
	}
}

func livenessFrame(f []byte) bool { return f[0] == kindProbe || f[0] == kindProbeReply }

func closeNotice(f []byte) bool { return f[0] == kindProbe && f[1]&flagClosing != 0 }

func goodbye(f []byte) bool { return closeNotice(f) && f[1]&flagSuspending != 0 }

func handshakeFrame(f []byte) bool { return wgControlFrame(f) && !keepalive(f[HeaderSize:]) }

// maxUnit is, for a datagram transport, the path MTU less the IP and UDP
// headers. WireGuard's own data overhead (32 bytes) comes off the result for
// the TUN's MTU.
func MessageBudget(t transport.Transport, s transport.Shaping, maxUnit int) int {
	return max(min(transport.MaxPacket(t, s, maxUnit)-HeaderSize, MaxMessageSize), 0)
}
