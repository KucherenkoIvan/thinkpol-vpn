package transport

import "encoding/binary"

// Resends are kernel counts of bytes a stream link's outer connection sent,
// retransmissions included (on macOS and Windows assumed: TCPResends), and retransmitted.
type Resends struct {
	Sent, Resent uint64
}

const tcpInfoV0Size = 88

// parseTCPInfoV0 reads BytesOut and BytesRetrans of Windows' TCP_INFO_v0, laid
// out as C lays it out on x64. BytesRetrans is 32 bits and starts again after
// 4 GiB; a reader sees a count go back and starts its window again.
func parseTCPInfoV0(b []byte) (Resends, bool) {
	if len(b) < tcpInfoV0Size {
		return Resends{}, false
	}
	return Resends{Sent: binary.LittleEndian.Uint64(b[48:]), Resent: uint64(binary.LittleEndian.Uint32(b[68:]))}, true
}
