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
