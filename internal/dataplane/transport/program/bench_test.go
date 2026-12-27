package program_test

import (
	"sync/atomic"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
)

// BenchmarkPassThrough sends packets from one core to another through a program each,
// over loopback: what a plugin's link carries at most.
func BenchmarkPassThrough(b *testing.B) {
	const size = 1280
	path := build(b, "transport-go")
	for name, perMessage := range map[string]int{"a packet a message": 1, "32 packets a message": 32} {
		b.Run(name, func(b *testing.B) {
			var last atomic.Int64
			address, credential := freeAddress(b, &last), []byte("a credential of the space's")
			ln, err := run(b, path).Listen(b.Context(), transport.ListenConfig{Address: address}, transport.Admission{
				Peers:      transport.NewPeerTable(transport.PeerLink{Verifier: credential}),
				Camouflage: &transporttest.Recorder{},
			})
			if err != nil {
				b.Fatal(err)
			}
			from, err := run(b, path).Dial(b.Context(), address, transport.DialConfig{Credential: credential})
			if err != nil {
				b.Fatal(err)
			}
			packet := make([]byte, size)
			packet[0] = 4 // WireGuard's data
			send := func(more bool) {
				if _, _, err := from.(transport.BatchWriter).WriteFrame(packet, more); err != nil {
					b.Error(err)
				}
			}
			send(false)
			to, _, err := ln.Accept(b.Context())
			if err != nil {
				b.Fatal(err)
			}
			buf := make([]byte, transport.MaxPacketSize)
			if _, err := to.ReadPacket(buf); err != nil {
				b.Fatal(err)
			}
			b.SetBytes(size)
			b.ResetTimer()
			go func() {
				for i := range b.N {
					send((i+1)%perMessage != 0 && i+1 < b.N)
				}
			}()
			for range b.N {
				if _, err := to.ReadPacket(buf); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
