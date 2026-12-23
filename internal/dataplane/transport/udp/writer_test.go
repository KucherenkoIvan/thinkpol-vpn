package udp

import (
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Every datagram of a batch is judged alone: what doesn't authenticate between two of
// a link's goes to the camouflage and takes neither with it.
func TestStrangersInABatchTakeNothingWithThem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.tap.hold(true)
		client := f.dial()
		for _, p := range []string{"one", "two", "six"} {
			write(t, client, p)
		}
		genuine := f.tap.takeHeld(3)
		one, two, three := genuine[0], genuine[1], genuine[2]
		forged := append([]byte(nil), two...)
		forged[len(forged)-1] ^= 1
		if err := f.net.listen("").WriteBatch([][]byte{one, forged, two[:len(two)-1], two, make([]byte, maxDatagram+1), one, {}, three}, f.listener.Addr()); err != nil {
			t.Fatal(err)
		}
		got := reads(f.accept())
		for _, p := range []string{"one", "two", "six"} {
			expectPacket(t, got, []byte(p))
		}
		expectNoPacket(t, got)
		if n := f.camo.Calls(); n != 5 {
			t.Errorf("%d datagrams reached the camouflage, want the forged, the truncated, the oversized, the replayed and the empty one", n)
		}
	})
}

func TestClosingALinkDropsWhatItHolds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		client := f.dial()
		write(t, client, "hello")
		server := f.accept()
		up, down := f.tap.captured()
		for name, l := range map[string]transport.Link{"dialer": client, "listener": server} {
			w := l.(transport.BatchWriter)
			for range 3 {
				if _, _, err := w.WriteFrame([]byte("held"), true); err != nil {
					t.Fatal(err)
				}
			}
			_ = l.Close()
			if _, _, err := w.WriteFrame([]byte("late"), false); !errors.Is(err, net.ErrClosed) {
				t.Errorf("%s: writing after the close: %v", name, err)
			}
		}
		// A second link's datagram comes after anything the first ones wrote.
		write(t, f.dial(), "again")
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		if _, _, err := f.listener.Accept(ctx); err != nil {
			t.Fatal(err)
		}
		if nowUp, nowDown := f.tap.captured(); len(nowUp) != len(up)+1 || len(nowDown) != len(down) {
			t.Errorf("%d datagrams up and %d down after the close, want 1 and 0", len(nowUp)-len(up), len(nowDown)-len(down))
		}
	})
}

// A run longer than a batch goes out as it fills, not at its end.
func TestALongRunIsWrittenAsItFills(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		w := f.dial().(transport.BatchWriter)
		for i := range maxBatch {
			held, capped, err := w.WriteFrame([]byte{byte(i)}, true)
			if last := i == maxBatch-1; err != nil || capped != last || !last && held != i+1 || last && held != 0 {
				t.Fatalf("frame %d: %d held, capped %v, %v", i, held, capped, err)
			}
		}
		got := reads(f.accept())
		for i := range maxBatch {
			expectPacket(t, got, []byte{byte(i)})
		}
	})
}

func TestAClosedDialerDeliversNothingItReadBefore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		client := f.dial().(*dialLink)
		write(t, client, "hello")
		server := f.accept().(*serverLink)
		if _, _, err := server.WriteFrame([]byte("late"), true); err != nil {
			t.Fatal(err)
		}
		client.batch = []transport.Datagram{{B: server.held[0]}}
		_ = client.Close()
		if n, err := client.ReadPacket(make([]byte, transport.MaxPacketSize)); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("read %d bytes, %v", n, err)
		}
	})
}
