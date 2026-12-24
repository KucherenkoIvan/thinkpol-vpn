package path

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// OnUp tells of a neighbor that can be reached again, not of each of its links.
func TestANeighborThatComesUpIsToldOnce(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var ups atomic.Int32
		h := newHarness(t, func(o *Options) { o.OnUp = func(NodeID) { ups.Add(1) } }) // at both ends
		is := func(what string, want int32) {
			t.Helper()
			if got := ups.Load(); got != want {
				t.Fatalf("%s: told %d times, want %d", what, got, want)
			}
		}
		_, _, ab1, ba1 := h.link("udp", transport.Shaping{})
		h.run(time.Second, nil)
		is("the first link", 2)
		la, _, ab2, ba2 := h.link("reality", transport.Shaping{})
		h.run(time.Second, nil)
		is("a second link", 2)
		lose(ab1, ba1, ab2, ba2)
		h.until("the links closed", time.Minute, la.closed, nil)
		h.run(10*time.Second, nil)
		h.link("udp", transport.Shaping{})
		h.run(time.Second, nil)
		is("back after an outage", 4)
	})
}

// Over udp a neighbor may restart without a link going down here. The neighbor is
// told of again, and a machine that asks to join asks again.
func TestANeighborThatRestartsUnseenIsToldOfAgain(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var ups, asks, answers atomic.Int32
		opts := []func(*Options){
			func(o *Options) {
				o.OnUp = func(NodeID) { ups.Add(1) }
				o.Ask, o.OnAnswer = []byte("may I?"), func([]byte) { answers.Add(1) }
			},
			func(o *Options) {
				o.Rand = &firstSeqs{seqs: []uint32{1 << 20, 1 << 30, 5}}
				o.OnAsk = func(transport.Identity, []byte) []byte { asks.Add(1); return []byte("yes") }
			},
		}
		h := newHarness(t, func(o *Options) { opts[0](o); opts = opts[1:] })
		la, lb, _, _ := h.link("udp", transport.Shaping{})
		for n := int32(1); n <= 3; n++ {
			h.run(time.Minute, nil)
			if ups.Load() != n || asks.Load() != n || answers.Load() != n || !la.up() {
				t.Fatalf("after %d restarts: told %d times, asked %d times, answered %d; still up: %v", n-1, ups.Load(), asks.Load(), answers.Load(), la.up())
			}
			if n < 3 {
				lb = h.reattach(lb)
			}
		}
	})
}
