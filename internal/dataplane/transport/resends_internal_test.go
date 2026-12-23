package transport

import (
	"encoding/binary"
	"testing"
)

// TestWindowsTCPInfoIsReadByItsLayout writes the fields of TCP_INFO_v0 one after
// another, each at its C alignment, all different.
func TestWindowsTCPInfoIsReadByItsLayout(t *testing.T) {
	var b []byte
	put := func(size int, v uint64) {
		for len(b)%size != 0 {
			b = append(b, 0xee)
		}
		b = append(b, binary.LittleEndian.AppendUint64(nil, v)[:size]...)
	}
	put(4, 1) // State
	put(4, 2) // Mss
	put(8, 3) // ConnectionTimeMs
	put(1, 1) // TimestampsEnabled
	for i := range uint64(7) {
		put(4, 10+i) // RttUs, MinRttUs, BytesInFlight, Cwnd, SndWnd, RcvWnd, RcvBuf
	}
	put(8, 5<<32) // BytesOut
	put(8, 6<<32) // BytesIn
	put(4, 7)     // BytesReordered
	put(4, 1234)  // BytesRetrans
	put(4, 8)     // FastRetrans
	put(4, 9)     // DupAcksIn
	put(4, 10)    // TimeoutEpisodes
	put(1, 11)    // SynRetrans
	if _, ok := parseTCPInfoV0(b); ok {
		t.Error("a struct cut short was read")
	}
	put(8, 0) // the end's padding
	got, ok := parseTCPInfoV0(b[:tcpInfoV0Size])
	if want := (Resends{Sent: 5 << 32, Resent: 1234}); !ok || got != want {
		t.Errorf("got %+v, %v; want %+v", got, ok, want)
	}
}
