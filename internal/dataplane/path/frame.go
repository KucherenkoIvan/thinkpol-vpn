package path

import (
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

type NodeID = transport.NodeID

// Frames are what the path layer puts inside a link's packets. The link
// seals them, so none of this is visible on the wire.
//
//	packet:          kind=6 | hop limit [1] | destination [8] | source [8] | seq [4] | ack [4] | WireGuard message
//	probe, reply:    kind=2, 3 | flags [1] | token [8] | seq [4] | ack [4]
//	V1 packet:       kind=1 | hop limit [1] | destination [8] | source [8] | WireGuard message
//	V1 probe, reply: kind=2, 3 | flags [1] | token [8]
//
// Flags: bit 0, the sender reads acks; bit 1, a close notice (a probe the far
// end obeys by closing the link, without a reply). Seq and ack are per link
// and serial numbers (RFC 1982): seq starts at random, ack is the newest seq
// read (docs/design/path-liveness.md, "Acks in the frames"). A link writes V1
// frames, which nodes from before acks read, until the far end shows it reads
// acks. A V1 probe with bit 0 set carries the sender's first seq less one in
// the first four bytes of its token, so the far end has an ack to send at
// once.
//
// A frame of any other kind is dropped, so a kind added later is ignored by
// nodes from before it.
const (
	kindPacketV1   = 1
	kindProbe      = 2
	kindProbeReply = 3
	kindPacket     = 6

	flagReadsAcks = 1 << 0
	flagClosing   = 1 << 1

	HeaderSize     = 26
	headerSizeV1   = 18
	seqAckSize     = HeaderSize - headerSizeV1
	MaxMessageSize = transport.MaxPacketSize - HeaderSize
	// A loop in the maps' routes drops a packet after at most DefaultHopLimit-1
	// relays.
	DefaultHopLimit = 8

	probeSize   = 18
	probeSizeV1 = 10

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

func parsePacket(f []byte) (header, int, bool) {
	var off int
	switch f[0] {
	case kindPacket:
		off = HeaderSize
	case kindPacketV1:
		off = headerSizeV1
	default:
		return header{}, 0, false
	}
	if len(f) <= off || f[1] == 0 {
		return header{}, 0, false
	}
	var h header
	h.hopLimit = f[1]
	copy(h.dst[:], f[2:10])
	copy(h.src[:], f[10:18])
	return h, off, true
}

// seqAck returns -1 for a V1 frame.
func seqAck(f []byte) int {
	switch {
	case f[0] == kindPacket && len(f) > HeaderSize:
		return headerSizeV1
	case livenessFrame(f) && len(f) == probeSize:
		return probeSizeV1
	}
	return -1
}

// toV1 works in place. f must have seq and ack.
func toV1(f []byte) []byte {
	copy(f[seqAckSize:HeaderSize], f[:headerSizeV1])
	f[seqAckSize] = kindPacketV1
	return f[seqAckSize:]
}

// fromV1 works in the same buffer: cap(f) must allow seqAckSize more. Seq and
// ack are left for the writer.
func fromV1(f []byte) []byte {
	n := len(f)
	f = f[:n+seqAckSize]
	copy(f[HeaderSize:], f[headerSizeV1:n])
	f[0] = kindPacket
	return f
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
//	type [1] | 0 [3] | token [8] | 0 [20]
//
// A probe goes to the frame's destination, which answers it. A relay with no way
// on to the destination sends it back as msgNoWay.
const (
	msgProbe  = 5
	msgAnswer = 6
	msgNoWay  = 7
)

func pathMessage(m []byte) bool {
	return len(m) == keepaliveSize && m[0] >= msgProbe && m[0] <= msgNoWay && m[1] == 0 && m[2] == 0 && m[3] == 0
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
	_, off, ok := parsePacket(f)
	if !ok {
		return false
	}
	switch m := f[off:]; wgType(m) {
	case wgInitiation, wgResponse, wgCookie:
		return true
	case wgData:
		return keepalive(m)
	}
	return pathMessage(f[off:])
}

func livenessFrame(f []byte) bool { return f[0] == kindProbe || f[0] == kindProbeReply }

func closeNotice(f []byte) bool { return f[0] == kindProbe && f[1]&flagClosing != 0 }

func handshakeFrame(f []byte) bool {
	_, off, _ := parsePacket(f)
	return wgControlFrame(f) && !keepalive(f[off:])
}

// maxUnit is, for a datagram transport, the path MTU less the IP and UDP
// headers. WireGuard's own data overhead (32 bytes) comes off the result for
// the TUN's MTU.
func MessageBudget(t transport.Transport, s transport.Shaping, maxUnit int) int {
	return max(min(transport.MaxPacket(t, s, maxUnit)-HeaderSize, MaxMessageSize), 0)
}
