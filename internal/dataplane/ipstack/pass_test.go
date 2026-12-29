//go:build !windows

package ipstack_test

import (
	"io"
	"net"
	"net/netip"
	"runtime"
	"sync"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack/ipstacktest"
)

const senders = 64 << 10 // what the senders' own stack holds of a connection each way, at most

func heap() int {
	var m runtime.MemStats
	runtime.GC()
	runtime.GC() // a pool keeps what it has through one
	runtime.ReadMemStats(&m)
	return int(m.HeapAlloc)
}

// fill writes to c until nobody takes any more.
func fill(c net.Conn, b []byte) {
	for {
		_ = c.SetWriteDeadline(time.Now().Add(300 * time.Millisecond))
		if _, err := c.Write(b); err != nil {
			return
		}
	}
}

// Fast connections get more memory, one member's a share of it, and together they hold no more
// than there is, when neither end reads any longer.
func TestTheMemoryOfConnections(t *testing.T) {
	const buffer, all, one, each = 32 << 10, 12 << 20, 4 << 20, 20
	owners := []netip.Addr{netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("100.64.0.2")}
	a := newSender(t, ipstack.Options{Owner: func(a netip.Addr) (netip.Addr, bool) { return a, true }, Buffer: buffer, Spare: ipstack.Bound{All: all, One: one}})
	send := tcpip.TCPSendBufferSizeRangeOption{Min: 4 << 10, Default: senders, Max: senders}
	receive := tcpip.TCPReceiveBufferSizeRangeOption{Min: 4 << 10, Default: senders, Max: senders}
	a.SetTransportProtocolOption(tcp.ProtocolNumber, &send)
	a.SetTransportProtocolOption(tcp.ProtocolNumber, &receive)
	before := heap()

	var full sync.WaitGroup
	for _, owner := range owners {
		for range each {
			to, got := ipstacktest.FarEnd(t, "127.0.0.1:0")
			near, err := a.ConnectFrom(t, owner, to)
			if err != nil {
				t.Fatal(err)
			}
			far := <-got
			for _, ends := range [][2]net.Conn{{near, far}, {far, near}} {
				full.Go(func() {
					go fill(ends[0], make([]byte, 64<<10))
					b := make([]byte, 64<<10)
					for n := 0; n < 8<<20; {
						more, err := ends[1].Read(b)
						if err != nil {
							t.Error(err)
							return
						}
						n += more
					}
				})
			}
		}
	}
	full.Wait()
	time.Sleep(time.Second) //nolint:forbidigo // for what is still written to get stuck
	grown := map[netip.Addr]int{}
	for _, e := range a.f.Stack.RegisteredEndpoints() {
		ep := e.(*tcp.Endpoint)
		from, _ := netip.AddrFromSlice(ep.TransportEndpointInfo.ID.RemoteAddress.AsSlice())
		o := ep.SocketOptions()
		grown[from] += int(o.GetReceiveBufferSize()+2*o.GetSendBufferSize()) - 2*buffer
	}
	for _, owner := range owners {
		if grown[owner] < one/2 || grown[owner] > one {
			t.Errorf("%v has %d KB more than at first", owner, grown[owner]>>10)
		}
	}
	const holds = 2*each*2*(buffer+buffer/8) + 2*one
	if h := heap() - before; h > holds+2*each*2*senders+8<<20 {
		t.Errorf("%d MB are held, of %d", h>>20, holds>>20)
	} else {
		t.Logf("%d MB are held, of %d", h>>20, holds>>20)
	}
}

// A far end that sends byte by byte to a sender who takes nothing: each is a segment, which
// takes hundreds of times its data.
func TestTheMemoryOfSmallSegments(t *testing.T) {
	const connections = 20
	a := newSender(t, ipstack.Options{Buffer: 32 << 10})
	receive := tcpip.TCPReceiveBufferSizeRangeOption{Min: 1, Default: 4 << 10, Max: 4 << 10}
	a.SetTransportProtocolOption(tcp.ProtocolNumber, &receive)
	before := heap()
	var fars []net.Conn
	for range connections {
		_, far := a.Ends(t, "127.0.0.1:0")
		fars = append(fars, far)
	}
	for range 3000 {
		for _, far := range fars { // by turns, or the kernel puts them together
			if _, err := far.Write([]byte{1}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if h := heap() - before; h > connections*150<<10 {
		t.Errorf("%d KB are held of a connection", h/connections>>10)
	} else {
		t.Logf("%d KB are held of a connection", h/connections>>10)
	}
}

// A connection that both ends have closed counts for as long as its last bytes are held.
func TestAConnectionThatNobodyAcknowledges(t *testing.T) {
	a := newSender(t, ipstack.Options{})
	near, far := a.Ends(t, "127.0.0.1:0")
	a.lost.Store(true)
	if _, err := far.Write([]byte("the last bytes")); err != nil {
		t.Fatal(err)
	}
	_ = far.CloseWrite()
	_ = near.Close()
	if n, err := far.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal(n, err)
	}
	time.Sleep(200 * time.Millisecond) //nolint:forbidigo // it would be gone by now
	if n, _ := a.f.Len(); n != 1 {
		t.Errorf("%d connections", n)
	}
}
