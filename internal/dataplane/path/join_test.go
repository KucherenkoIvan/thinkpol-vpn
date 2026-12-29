package path_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

var anAsk, anAnswer = bytes.Repeat([]byte{0xa5}, 544), bytes.Repeat([]byte{0x5a}, 256)

// door is a server s with a place, and what was asked there.
type door struct {
	*fabric
	secret []byte

	mu    sync.Mutex
	asked []transport.Identity
	heard []path.NodeID // who told a version
}

func newDoor(f *fabric) *door {
	d := &door{fabric: f, secret: []byte("the place's secret")}
	f.opts.OnAsk = func(from transport.Identity, b []byte) []byte {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.asked = append(d.asked, from)
		if !bytes.Equal(b, anAsk) {
			return nil
		}
		return anAnswer
	}
	f.opts.OnVersion = func(from path.NodeID, _ uint64) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.heard = append(d.heard, from)
	}
	f.add("s", "member", "far")
	f.dial("member", "s")
	f.dial("s", "far")
	f.route("s", "far", "far")
	s := f.node("s")
	s.SetVersion(77)
	s.inbound = append(s.inbound, transport.PeerLink{Peer: transport.Identity{Node: id("new"), Place: true}, Verifier: d.secret})
	s.peers.Set(s.inbound)
	synctest.Wait()
	return d
}

func (d *door) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.asked)
}

// stranger speaks to the place by hand.
func (d *door) stranger() transport.Link {
	d.t.Helper()
	l, err := d.tr.Dial(context.Background(), "s", transport.DialConfig{Credential: d.secret})
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { _ = l.Close() })
	return l
}

func joinFrame(body []byte) []byte {
	return append(append([]byte{7}, make([]byte, 25)...), body...)
}

func TestAPlaceTakesNothingButAnAsk(t *testing.T) {
	probe := append([]byte{2, 0, 1, 2, 3, 4, 5, 6, 7, 8}, unreadProbe...)
	for name, frame := range map[string][]byte{
		"a packet for another node": packet(8, "far", "new", wgMsg("x")),
		"a packet as a member":      packet(8, "far", "member", wgMsg("x")),
		"a packet for the server":   packet(8, "s", "new", wgMsg("x")),
		"an unknown kind":           {9, 0, 0, 0},
		"a cut probe":               probe[:len(probe)-1],
		"an empty ask":              joinFrame(nil),
		"an ask that isn't one":     joinFrame([]byte("x")),
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
				d := newDoor(f)
				before := f.node("s").Counters()
				l := d.stranger()
				if err := l.WritePacket(frame); err != nil {
					t.Fatal(err)
				}
				buf := make([]byte, transport.MaxPacketSize)
				for {
					n, err := l.ReadPacket(buf)
					if errors.Is(err, net.ErrClosed) {
						break
					}
					if err != nil || buf[0] != 2 {
						t.Fatalf("got %x, %v", buf[:n], err)
					}
				}
				after := f.node("s").Counters()
				if after.Forwarded != before.Forwarded || after.Delivered != before.Delivered || after.UnknownPeer != before.UnknownPeer {
					t.Errorf("it got through: %+v", after)
				}
			})
		})
	}
}

// A place's machine learns nothing of the space, tells nothing the server acts
// on, and is no neighbor: no other node can speak in its name either.
func TestAPlaceIsNoNeighbor(t *testing.T) {
	inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
		d := newDoor(f)
		l := d.stranger()
		probe := append([]byte{2, 0, 1, 2, 3, 4, 5, 6, 7, 8}, unreadProbe...)
		binary.BigEndian.PutUint64(probe[18:], 1000)
		if err := l.WritePacket(probe); err != nil {
			t.Fatal(err)
		}
		if err := l.WritePacket(joinFrame(anAsk)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, transport.MaxPacketSize)
		for kinds := map[byte]bool{}; !kinds[2] || !kinds[3] || !kinds[7]; {
			n, err := l.ReadPacket(buf)
			if err != nil {
				t.Fatal(err)
			}
			kinds[buf[0]] = true
			switch {
			case buf[0] == 7 && !bytes.Equal(buf[26:n], anAnswer):
				t.Errorf("answered %x", buf[:n])
			case buf[0] != 7 && binary.BigEndian.Uint64(buf[18:n]) != 0:
				t.Errorf("a stranger is told the map's version: %x", buf[:n])
			}
		}
		synctest.Wait()
		if _, ok := f.neighbor("s", "new"); ok {
			t.Error("the place shows as a neighbor")
		}
		d.mu.Lock()
		for _, from := range d.heard {
			if from == id("new") {
				t.Error("a stranger's version was taken")
			}
		}
		d.mu.Unlock()
		before := f.node("s").Counters().Spoofed
		if err := f.rawLink("member2", "s").WritePacket(packet(8, "far", "new", wgMsg("x"))); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if f.node("s").Counters().Spoofed != before+1 {
			t.Error("a packet in the waiting machine's name was relayed")
		}
	})
}

func TestAsksPerConnectionAreFew(t *testing.T) {
	inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
		d := newDoor(f)
		l := d.stranger()
		for range 20 {
			_ = l.WritePacket(joinFrame(anAsk))
		}
		synctest.Wait()
		if n := d.count(); n != 8 {
			t.Errorf("%d asks were read", n)
		}
	})
}

// joins makes from ask at s's place.
func (d *door) joins(from string) (answers func() int) {
	d.t.Helper()
	var mu sync.Mutex
	n := 0
	saved := d.opts
	d.opts.Ask = anAsk
	d.opts.OnAnswer = func(b []byte) {
		mu.Lock()
		defer mu.Unlock()
		if !bytes.Equal(b, anAnswer) {
			d.t.Errorf("answer %x", b)
		}
		n++
	}
	d.add(from)
	d.opts = saved
	d.node(from).Update(path.Table{Links: []path.Link{{Node: id("s"), Endpoints: []path.Endpoint{{
		Transport: memory.Name, Dialer: silenceable{f: d.fabric, from: from, to: "s"}, Address: "s",
		Config: transport.DialConfig{Credential: d.secret},
	}}}}})
	return func() int {
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

// Nothing repeats but what got lost, and that goes when the link speaks anyway.
func TestAnAskIsSentUntilAnswered(t *testing.T) {
	for _, tc := range []struct {
		name, from, to string
	}{{"the first ask lost", "new", "s"}, {"the first answer lost", "s", "new"}, {"none lost", "", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, memory.Datagram, func(t *testing.T, f *fabric) {
				d := newDoor(f)
				lost := 0
				f.setDrop(func(from, to string, frame []byte) bool {
					if frame[0] == 7 && from == tc.from && to == tc.to && lost == 0 {
						lost++
						return true
					}
					return false
				})
				answers := d.joins("new")
				pass(20 * time.Second)
				if got := answers(); got != 1 {
					t.Errorf("answered %d times", got)
				}
				want := 1
				if tc.from == "s" {
					want = 2
				}
				pass(time.Minute)
				if got := d.count(); got != want {
					t.Errorf("asked %d times, want %d", got, want)
				}
			})
		})
	}
}

func tellsNewsAtOnce(f *fabric) {
	f.opts.Links = map[string]path.LinkOptions{memory.Name: {DefaultTiming: func() transport.Timing {
		timing := memory.NewNetwork(memory.Datagram).DefaultTiming()
		timing.TellsNewsAtOnce = true
		return timing
	}}}
}

// Over a transport that tells news at once a lost ask or answer costs a second, not the wait
// for the link's next check, and a far end that is slow for a minute doesn't use up the asks.
func TestWhatIsLostGoesAgainSoon(t *testing.T) {
	for _, tc := range []struct {
		name, from string
		lossy      time.Duration // from the first that is lost
		answered   time.Duration
		asks       int
	}{
		{"the first ask", "new", 0, 1500 * time.Millisecond, 1},
		{"the first answer", "s", 0, 1500 * time.Millisecond, 2},
		{"every answer for a minute", "s", time.Minute, 64 * time.Second, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, memory.Datagram, func(t *testing.T, f *fabric) {
				tellsNewsAtOnce(f)
				d := newDoor(f)
				var mu sync.Mutex
				var first time.Time
				f.setDrop(func(from, to string, frame []byte) bool {
					mu.Lock()
					defer mu.Unlock()
					if frame[0] != 7 || from != tc.from {
						return false
					}
					if first.IsZero() {
						first = time.Now()
					}
					return time.Since(first) <= tc.lossy
				})
				answers := d.joins("new")
				pass(tc.answered)
				if got := answers(); got != 1 {
					t.Errorf("answered %d times within %v", got, tc.answered)
				}
				pass(5 * time.Minute)
				if got := d.count(); got != tc.asks {
					t.Errorf("asked %d times, want %d", got, tc.asks)
				}
			})
		})
	}
}

// Over a transport that tells news at once the machine needs no other connection.
func TestHangingUpTellsTheNewAnswer(t *testing.T) {
	inBubble(t, memory.Datagram, func(t *testing.T, f *fabric) {
		tellsNewsAtOnce(f)
		d := newDoor(f)
		answers := d.joins("new")
		pass(time.Second)
		f.setDrop(func(from, _ string, frame []byte) bool { return from == "new" && frame[0] == 7 })
		f.node("s").HangUp(id("new"))
		pass(time.Second)
		if got := answers(); got != 2 {
			t.Errorf("answered %d times, want the first and the new one", got)
		}
	})
}

func TestHangingUpMakesAMachineAskAgain(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		d := newDoor(f)
		answers := d.joins("new")
		pass(time.Second)
		if got := answers(); got != 1 {
			t.Fatalf("answered %d times", got)
		}
		f.node("s").HangUp(id("new"))
		f.node("s").HangUp(id("member")) // a neighbor, not a place
		pass(time.Second)
		if got := answers(); got != 2 {
			t.Errorf("answered %d times", got)
		}
		if !f.isUp("member", "s") {
			t.Error("a neighbor was hung up on")
		}
	})
}
