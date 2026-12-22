package reality

import (
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// watchedWait is a gate's descriptor that tells the test how its waits go. Each
// record is one, most over at once.
type watchedWait struct {
	syscall.RawConn
	held  chan struct{} // the kernel refused a waiting writer
	ended func(error)   // on the writer's goroutine, before it writes
}

func (w *watchedWait) Write(f func(uintptr) bool) error {
	err := w.RawConn.Write(func(fd uintptr) bool {
		ok := f(fd)
		if !ok {
			select {
			case w.held <- struct{}{}:
			default:
			}
		}
		return ok
	})
	w.ended(err)
	return err
}

// inSendBuffer is l's bytes sent and unacknowledged, and not yet sent.
func inSendBuffer(t *testing.T, l *link) int {
	t.Helper()
	raw, err := l.tcp.(syscall.Conn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var info *unix.TCPConnectionInfo
	var gerr error
	if err := raw.Control(func(fd uintptr) {
		info, gerr = unix.GetsockoptTCPConnectionInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO)
	}); err != nil || gerr != nil {
		t.Fatalf("TCP_CONNECTION_INFO: %v %v", err, gerr)
	}
	return int(info.Snd_sbbytes)
}

func connected(t *testing.T, tr *Transport) (near, far *link) {
	t.Helper()
	k := newKeys(t)
	id, _ := shortIDs()
	ln := listenFor(t, tr, k, 0, peerLink(id))
	d, err := dial(t, tr, ln.Addr().String(), k, id)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := accept(t, ln)
	return d.(*link), a.(*link)
}

// exchange sends a packet from one end to the other.
func exchange(t *testing.T, from, to *link) {
	t.Helper()
	if err := from.WritePacket([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, err := to.ReadPacket(make([]byte, transport.MaxPacketSize)); err != nil {
		t.Fatal(err)
	}
}

// drain reads far until it closes.
func drain(far *link) error {
	buf := make([]byte, transport.MaxPacketSize)
	for {
		if _, err := far.ReadPacket(buf); err != nil {
			return err
		}
	}
}

// On macOS a link whose peer stopped reading holds its bound and at most one record
// unsent, and a record still goes out once the give-up passes. While its writer
// waits, the link reads and takes a new bound, and another link writes. The peer
// reading again wakes the writer, and closing the link ends the wait with a clean end
// of stream.
func TestAStalledPeerHoldsTheWriterAtTheBound(t *testing.T) {
	packet := make([]byte, 1400)
	for _, c := range []struct {
		name   string
		tr     *Transport
		record int
		write  func(*link) error
	}{
		{"a record per packet", newTransport(Options{NotSentAuto: true}), len(packet) + Overhead,
			func(l *link) error { return l.WritePacket(packet) }},
		{"coalescing", coalescing(t, Options{NotSentAuto: true}), maxUnit,
			func(l *link) error {
				for i := range 12 {
					if _, _, err := l.WriteFrame(packet, i < 11); err != nil {
						return err
					}
				}
				return nil
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var gaveUp, woken bool
			w := &watchedWait{held: make(chan struct{}, 1)}
			stalled := func() (near, far *link) {
				near, far = connected(t, c.tr)
				near.co.cap.Store(0) // full records
				exchange(t, far, near)
				var held int
				w.ended = func(err error) {
					woken = err == nil
					if gaveUp = errors.Is(err, os.ErrDeadlineExceeded); gaveUp {
						held = inSendBuffer(t, near)
					}
				}
				w.RawConn, near.bound.gate.raw = near.bound.gate.raw, w
				write := func() {
					if err := c.write(near); err != nil {
						t.Fatal(err)
					}
				}
				// Only a give-up tells a stalled peer from one an ack behind.
				for gaveUp = false; !gaveUp; {
					write()
				}
				if held < NotSentAutoMin/2 || held > NotSentAutoMin+c.record {
					t.Errorf("the socket held %d bytes, want about %d and at most a record of %d more", held, NotSentAutoMin, c.record)
				}
				// The kernel fills the last of a stalled peer's window
				// later: far past the bound, that wakes nobody.
				near.bound.gate.giveUp = time.Nanosecond
				for inSendBuffer(t, near) < 6*NotSentAutoMin {
					write()
				}
				near.bound.gate.giveUp = 20 * time.Second
				return near, far
			}
			wait := func(l *link) (wrote chan error) {
				select {
				case <-w.held:
				default:
				}
				wrote = make(chan error, 1)
				go func() { wrote <- c.write(l) }()
				select {
				case <-w.held:
				case err := <-wrote:
					t.Fatalf("a write to a full socket returned %v without waiting", err)
				}
				return wrote
			}

			near, far := stalled()
			wrote := wait(near)
			exchange(t, far, near)
			otherNear, otherFar := connected(t, c.tr)
			exchange(t, otherNear, otherFar)
			if n, err := near.ObservePath(transport.PathView{SendRate: 1_000_000, MinRTT: 100 * time.Millisecond}); n != 25_000 || err != nil {
				t.Errorf("a new bound while the writer waited: %d, %v; want 25000", n, err)
			}
			select {
			case err := <-wrote:
				t.Fatalf("the write returned %v with the peer still stalled", err)
			default:
			}

			ended := make(chan error, 1)
			go func() { ended <- drain(far) }()
			if err := <-wrote; err != nil || !woken {
				t.Errorf("once the peer read again: %v, woken %v; want the kernel to wake the writer", err, woken)
			}
			_ = near.Close()
			if err := <-ended; !errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("the peer's stream ended with %v, want a clean end", err)
			}

			near, far = stalled()
			wrote = wait(near)
			_ = near.Close()
			if err := <-wrote; !errors.Is(err, net.ErrClosed) || gaveUp {
				t.Errorf("a waiting write on a closed link: %v, gave up %v", err, gaveUp)
			}
			if err := near.bound.gate.file.Close(); !errors.Is(err, os.ErrClosed) {
				t.Errorf("the closed link kept its gate's descriptor open (%v)", err)
			}
			if err := drain(far); !errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("the peer's stream ended with %v, want a clean end", err)
			}
		})
	}
}
