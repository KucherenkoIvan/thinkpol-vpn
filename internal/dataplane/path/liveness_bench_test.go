package path

import (
	"encoding/binary"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

type nowhere struct{ *pend }

func (nowhere) WritePacket([]byte) error { return nil }

// What liveness costs a packet written and one read that answers it.
func BenchmarkFrame(b *testing.B) {
	n, err := NewNode(NodeID{1}, Options{Links: builtIn})
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = n.Close() }()
	l := n.addLink(transport.Identity{Node: NodeID{2}}, nowhere{&pend{done: make(chan struct{})}}, true, "reality", 0, transport.Shaping{})
	out, in := make([]byte, HeaderSize+1000), make([]byte, HeaderSize+1000)
	out[0], in[0] = kindPacket, kindPacket
	b.ReportAllocs()
	for seq := uint32(0); b.Loop(); seq++ {
		if err := l.write(out, false); err != nil {
			b.Fatal(err)
		}
		binary.BigEndian.PutUint32(in[packetSeq:], seq)
		copy(in[packetSeq+4:], out[packetSeq:packetSeq+4])
		l.onFrame(n.now(), in, packetSeq, 0)
	}
}
