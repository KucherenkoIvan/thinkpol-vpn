package transport_test

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const batchWait = 5 * time.Second

func openBatchConn(t *testing.T, address string) (transport.BatchConn, *net.UDPConn) {
	t.Helper()
	pc, err := net.ListenPacket("udp", address)
	if err != nil {
		t.Fatal(err)
	}
	c := pc.(*net.UDPConn)
	_ = c.SetReadDeadline(time.Now().Add(batchWait))
	b := transport.NewBatchConn(c)
	t.Cleanup(func() { _ = b.Close() })
	return b, c
}

type got struct {
	from netip.AddrPort
	d    string
}

func readDatagrams(t *testing.T, b transport.BatchConn, n int) (all []got) {
	t.Helper()
	for len(all) < n {
		ds, err := b.ReadBatch()
		if err != nil {
			t.Fatalf("after %d of %d datagrams: %v", len(all), n, err)
		}
		for _, d := range ds {
			from := d.From.(*net.UDPAddr).AddrPort()
			all = append(all, got{netip.AddrPortFrom(from.Addr().Unmap(), from.Port()), string(d.B)})
		}
	}
	return all
}

func expectDatagrams(t *testing.T, b transport.BatchConn, from net.Addr, want ...[]byte) {
	t.Helper()
	for i, g := range readDatagrams(t, b, len(want)) {
		if g.d != string(want[i]) || g.from.Port() != from.(*net.UDPAddr).AddrPort().Port() {
			t.Fatalf("datagram %d: %d bytes from %v, want %d from %v", i, len(g.d), g.from, len(want[i]), from)
		}
	}
}

// batch is datagrams of the sizes given, no two alike.
func batch(sizes ...int) (ds [][]byte) {
	for i, n := range sizes {
		ds = append(ds, bytes.Repeat([]byte{byte(i + 1)}, n))
	}
	return ds
}

func same(n, size int) (sizes []int) {
	for range n {
		sizes = append(sizes, size)
	}
	return sizes
}

func TestBatchesArriveWholeAndInOrder(t *testing.T) {
	batches := map[string][][]byte{
		"one":                       batch(1),
		"one size":                  batch(same(20, 1460)...),
		"a shorter last":            batch(1460, 1460, 1460, 40),
		"more than one run carries": batch(same(130, 100)...),
		"more bytes than a run":     batch(same(12, 8000)...),
		"mixed":                     batch(40, 1460, 1460, 1000, 1000, 1460, 41, 1, 2, 2, 1),
		"empty ones among them":     batch(0, 0, 100, 0, 100, 100, 0),
	}
	for _, network := range []string{"127.0.0.1", "[::1]"} {
		for name, ds := range batches {
			t.Run(fmt.Sprintf("%s to %s", name, network), func(t *testing.T) {
				from, _ := openBatchConn(t, network+":0")
				to, _ := openBatchConn(t, network+":0")
				if err := from.WriteBatch(ds, to.LocalAddr()); err != nil {
					t.Fatal(err)
				}
				expectDatagrams(t, to, from.LocalAddr(), ds...)
			})
		}
	}
}

// A socket for both families takes and answers IPv4, as a listener on every
// address does.
func TestABatchOnADualStackSocket(t *testing.T) {
	both, _ := openBatchConn(t, "[::]:0")
	v4, _ := openBatchConn(t, "127.0.0.1:0")
	ds := batch(same(5, 1200)...)
	port := both.LocalAddr().(*net.UDPAddr).Port
	if err := v4.WriteBatch(ds, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}); err != nil {
		t.Fatal(err)
	}
	expectDatagrams(t, both, v4.LocalAddr(), ds...)
	if err := both.WriteBatch(ds, v4.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	expectDatagrams(t, v4, both.LocalAddr(), ds...)
}

func TestClientsInOneBatchStayApart(t *testing.T) {
	server, _ := openBatchConn(t, "127.0.0.1:0")
	a, _ := openBatchConn(t, "127.0.0.1:0")
	b, _ := openBatchConn(t, "127.0.0.1:0")
	var want []got
	for i := range 6 {
		c := []transport.BatchConn{a, b}[i%2]
		ds := batch(same(i+1, 1300)...)
		if err := c.WriteBatch(ds, server.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		for _, d := range ds {
			want = append(want, got{c.LocalAddr().(*net.UDPAddr).AddrPort(), string(d)})
		}
	}
	for i, g := range readDatagrams(t, server, len(want)) {
		if g != want[i] {
			t.Fatalf("datagram %d: %d bytes from %v, want %d from %v", i, len(g.d), g.from, len(want[i].d), want[i].from)
		}
	}
}

// A datagram the socket refuses is lost alone, wherever in the batch it is.
func TestARefusedDatagramIsLostAlone(t *testing.T) {
	const tooLong = 65535 // over what one IP packet carries
	for _, connected := range []bool{false, true} {
		for at := range 5 {
			t.Run(fmt.Sprintf("%d, connected %v", at, connected), func(t *testing.T) {
				server, _ := openBatchConn(t, "127.0.0.1:0")
				client, _ := openBatchConn(t, "127.0.0.1:0")
				to := server.LocalAddr()
				if connected {
					c, err := net.DialUDP("udp", nil, to.(*net.UDPAddr))
					if err != nil {
						t.Fatal(err)
					}
					client, to = transport.NewBatchConn(c), nil
					defer func() { _ = client.Close() }()
				}
				ds := batch(1000, 1000, 1000, 1000, 1000)
				var want [][]byte
				for i := range ds {
					if i == at {
						ds[i] = make([]byte, tooLong)
						continue
					}
					want = append(want, ds[i])
				}
				if err := client.WriteBatch(ds, to); (err != nil) != (at == len(ds)-1) {
					t.Errorf("error %v: want one only if the last was refused", err)
				}
				expectDatagrams(t, server, client.LocalAddr(), want...)
			})
		}
	}
}

func TestClosingABatchConn(t *testing.T) {
	b, c := openBatchConn(t, "127.0.0.1:0")
	_ = c.SetReadDeadline(time.Time{})
	read := make(chan error)
	go func() {
		_, err := b.ReadBatch()
		read <- err
	}()
	_ = b.Close()
	if err := <-read; !errors.Is(err, net.ErrClosed) {
		t.Errorf("reading: %v", err)
	}
	if err := b.WriteBatch(batch(10, 10), b.LocalAddr()); !errors.Is(err, net.ErrClosed) {
		t.Errorf("writing: %v", err)
	}
}

// Every link of a listener writes to the one socket.
func TestBatchesWrittenAtOnce(t *testing.T) {
	const writers, each = 4, 30
	from, _ := openBatchConn(t, "127.0.0.1:0")
	to := make([]transport.BatchConn, writers)
	var wg sync.WaitGroup
	for w := range to {
		to[w], _ = openBatchConn(t, "127.0.0.1:0")
		wg.Go(func() {
			for i := range each {
				ds := [][]byte{fmt.Appendf(nil, "%d %02d a", w, i), fmt.Appendf(nil, "%d %02d b", w, i)}
				if err := from.WriteBatch(ds, to[w].LocalAddr()); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	for w := range to {
		for i, g := range readDatagrams(t, to[w], 2*each) {
			if want := fmt.Sprintf("%d %02d %c", w, i/2, "ab"[i%2]); g.d != want {
				t.Fatalf("got %q, want %q", g.d, want)
			}
		}
	}
}
