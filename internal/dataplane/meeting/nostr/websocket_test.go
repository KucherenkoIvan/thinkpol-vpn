package nostr

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
)

func frameOf(first byte, p []byte) []byte {
	b := []byte{first}
	switch {
	case len(p) < 126:
		b = append(b, byte(len(p)))
	case len(p) <= 0xffff:
		b = binary.BigEndian.AppendUint16(append(b, 126), uint16(len(p)))
	default:
		b = binary.BigEndian.AppendUint64(append(b, 127), uint64(len(p)))
	}
	return append(b, p...)
}

// said is a connection on which the relay said r, and hears nothing.
type said struct {
	net.Conn
	r    io.Reader
	read int
}

func (s *said) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	s.read += n
	return n, err
}
func (s *said) Write(p []byte) (int, error)      { return len(p), nil }
func (s *said) SetReadDeadline(time.Time) error  { return nil }
func (s *said) SetWriteDeadline(time.Time) error { return nil }

func hearing(s *said) *websocket { return &websocket{Conn: s, r: bufio.NewReader(s)} }

func TestMessagesArePutTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		long, longer := bytes.Repeat([]byte("x"), maxMessage), bytes.Repeat([]byte("y"), 100_000)
		w := hearing(&said{r: bytes.NewReader(bytes.Join([][]byte{
			frameOf(final|opText, []byte("one")),
			frameOf(opText, []byte("t")), frameOf(final|opPing, []byte("ping")), frameOf(opContinued, []byte("w")), frameOf(final|opContinued, []byte("o")),
			frameOf(final|opText, longer),
			frameOf(opText, long), frameOf(opContinued, []byte("one more")), frameOf(final|opContinued, nil),
			frameOf(final|opText, long),
			frameOf(final|opText, []byte("last")),
			frameOf(final|opClose, nil), frameOf(final|opText, []byte("after the end")),
		}, nil))})
		for _, want := range [][]byte{[]byte("one"), []byte("two"), long, []byte("last")} {
			if got, err := w.message(); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("got %.20q, %v; want %.20q", got, err, want)
			}
		}
		if m, err := w.message(); err == nil {
			t.Errorf("after the close: %q", m)
		}
	})
}

func TestAFloodIsReadSlowly(t *testing.T) {
	for name, frame := range map[string][]byte{
		"small": frameOf(final|opText, []byte("{}")), "empty": frameOf(opContinued, nil),
		"large": frameOf(final|opText, make([]byte, maxMessage)), "too large": frameOf(final|opText, make([]byte, maxFrame)),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &said{r: io.LimitReader(repeated(frame), 100<<20)}
				w := hearing(s)
				began := time.Now()
				for time.Since(began) < time.Minute {
					if _, _, err := w.frame(); err != nil {
						t.Fatal(err)
					}
				}
				if most := 61*maxRate + maxFrame + 1<<20; s.read > most {
					t.Errorf("read %d in a minute, over %d", s.read, most)
				}
			})
		})
	}
}

type repeater struct {
	b  []byte
	at int
}

func repeated(b []byte) io.Reader { return &repeater{b: b} }

func (r *repeater) Read(p []byte) (int, error) {
	n := copy(p, r.b[r.at:])
	r.at = (r.at + n) % len(r.b)
	return n, nil
}

func TestASilentConnectionIsAsked(t *testing.T) {
	for name, answers := range map[string]bool{"it lives": true, "it is gone": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ours, relay := net.Pipe()
				defer func() { _ = relay.Close() }()
				var pings atomic.Int32
				go func() {
					for {
						b := make([]byte, 6)
						if _, err := io.ReadFull(relay, b); err != nil {
							return
						}
						if b[0] == final|opPing && b[1] == masked {
							pings.Add(1)
						}
						if answers {
							_, _ = relay.Write(frameOf(final|opPong, nil))
						}
					}
				}()
				began := time.Now()
				ended := make(chan time.Duration, 1)
				go func() {
					_, _ = (&websocket{Conn: ours, r: bufio.NewReader(ours)}).message()
					ended <- time.Since(began)
				}()
				if !answers {
					if took := <-ended; took < idleFor+pongIn || took > idleFor*5/4+pongIn || pings.Load() != 1 {
						t.Errorf("given up after %v and %d pings", took, pings.Load())
					}
					return
				}
				bubble.Pass(time.Hour)
				if len(ended) > 0 || pings.Load() < 60 || pings.Load() > 90 {
					t.Errorf("ended: %v, pings in an hour: %d", len(ended) > 0, pings.Load())
				}
				_ = ours.Close()
				<-ended
			})
		})
	}
}

func FuzzFrames(f *testing.F) {
	f.Add(frameOf(final|opText, []byte("one")))
	f.Add(append(frameOf(opText, make([]byte, 300)), frameOf(final|opContinued, make([]byte, 70_000))...))
	f.Add([]byte{final | opText, 127, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{final | opText, 126, 0xff})
	f.Add(frameOf(final|opPing, make([]byte, 65_000)))
	f.Fuzz(func(t *testing.T, stream []byte) {
		synctest.Test(t, func(t *testing.T) {
			w := hearing(&said{r: bytes.NewReader(stream)})
			for {
				m, err := w.message()
				if err != nil {
					return
				}
				if len(m) > maxMessage {
					t.Errorf("a message of %d bytes", len(m))
				}
			}
		})
	})
}
