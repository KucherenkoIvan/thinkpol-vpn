package path

import (
	"encoding/binary"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// versions records what a node hears (Options.OnVersion).
type versions struct {
	mu    sync.Mutex
	heard []uint64
}

func (v *versions) hear(_ NodeID, version uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.heard = append(v.heard, version)
}

func (v *versions) has(version uint64) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Contains(v.heard, version)
}

// hearing makes newHarness's nodes, A then B, report what they hear.
func hearing(more func(*Options)) (*[2]versions, func(*Options)) {
	var heard [2]versions
	n := 0
	return &heard, func(o *Options) {
		o.OnVersion = heard[n].hear
		n++
		if more != nil {
			more(o)
		}
	}
}

// A new map costs a busy link one probe an end, at a random moment within an
// idle link's wait, and then none: also when the first one is lost.
func TestABusyLinkTellsANewVersionInOneProbe(t *testing.T) {
	for _, tc := range []struct {
		name string
		lose int
	}{{"told at once", 0}, {"the first probe lost", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var waits []time.Duration
			for seed := range byte(6) {
				inBubble(t, func(t *testing.T) {
					heard, tune := hearing(func(o *Options) { o.Rand = newSeededRand(seed) })
					h := newHarness(t, tune)
					la, lb, ab, ba := h.link("udp", transport.Shaping{})
					both := func() { data(la); data(lb) }
					idle := la.lv.Idle
					h.run(time.Second, both)
					left := tc.lose
					ab.mu.Lock()
					ab.drop = func(f []byte) bool {
						if f[0] != kindProbe || left == 0 {
							return false
						}
						left--
						return true
					}
					ab.mu.Unlock()
					from := h.elapsed()
					h.a.SetVersion(7)
					limit := time.Duration(1+tc.lose)*idle.Max + time.Second
					waits = append(waits, h.until("B heard of version 7", limit, func() bool { return heard[1].has(7) }, both))
					h.run(3*idle.Max, both)
					if n := probes(ab, from); n != 1+tc.lose {
						t.Errorf("A sent %d probes, want %d", n, 1+tc.lose)
					}
					if n := probes(ba, from); n != 0 {
						t.Errorf("B, with nothing new to tell, sent %d probes", n)
					}
				})
			}
			slices.Sort(waits)
			if waits[len(waits)-1]-waits[0] < time.Second {
				t.Errorf("the waits aren't spread: %v", waits)
			}
		})
	}
}

// A transport that hides nothing in its rhythm may tell a new version at once.
func TestANewVersionIsToldAtOnceWhereTheTransportSaysSo(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		heard, tune := hearing(func(o *Options) {
			o.Links = map[string]LinkOptions{"udp": {DefaultTiming: func() transport.Timing {
				timing := builtIn["udp"].timing()
				timing.TellsNewsAtOnce = true
				return timing
			}}}
		})
		h := newHarness(t, tune)
		h.link("udp", transport.Shaping{})
		h.run(time.Second, nil)
		h.a.SetVersion(7)
		h.until("B heard of version 7", 100*time.Millisecond, func() bool { return heard[1].has(7) }, nil)
	})
}

// A neighbor that a map leaves out has to hear of it while its link is there.
func TestOneNeighborIsToldTheVersionAtOnce(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		heard, tune := hearing(nil)
		h := newHarness(t, tune)
		h.link("reality", transport.Shaping{})
		h.run(time.Second, nil)
		h.a.SetVersion(7)
		h.a.TellVersion(h.b.ID())
		h.until("B heard of version 7", 100*time.Millisecond, func() bool { return heard[1].has(7) }, nil)
	})
}

// On an idle link a new version goes in the next exchange, which comes when it
// would have, and every message keeps its size.
func TestAnIdleLinkTellsANewVersionWithoutAnExtraMessage(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		heard, tune := hearing(nil)
		seed := byte(0)
		h := newHarness(t, func(o *Options) {
			tune(o)
			seed++
			o.Rand = newSeededRand(seed)
		})
		la, _, ab, ba := h.link("reality", transport.Shaping{})
		idle := la.lv.Idle
		from := h.elapsed()
		for v := range uint64(10) {
			h.run(5*time.Second, nil)
			h.a.SetVersion(v + 1)
			h.run(idle.Max, nil)
			if !heard[1].has(v + 1) {
				t.Errorf("B didn't hear of version %d", v+1)
			}
		}
		var at []time.Duration
		for _, w := range []*wire{ab, ba} {
			w.mu.Lock()
			for _, r := range w.written {
				if len(r.f) != probeSize {
					t.Errorf("a message of %d bytes, want %d", len(r.f), probeSize)
				}
				if r.at >= from && r.f[0] == kindProbe {
					at = append(at, r.at)
				}
			}
			w.mu.Unlock()
		}
		slices.Sort(at)
		for i := 1; i < len(at); i++ {
			if gap := at[i] - at[i-1]; gap < idle.Min || gap > idle.Max {
				t.Errorf("an exchange %v after the last, want %v–%v", gap, idle.Min, idle.Max)
			}
		}
	})
}

// A link made after the change tells the version in its first probe, and the
// answer brings the far end's.
func TestANewLinksFirstExchangeCarriesBothVersions(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		heard, tune := hearing(nil)
		h := newHarness(t, tune)
		h.a.SetVersion(3)
		h.b.SetVersion(5)
		_, _, ab, _ := h.link("udp", transport.Shaping{})
		if !heard[0].has(5) || !heard[1].has(3) {
			t.Errorf("A heard %v, B %v", heard[0].heard, heard[1].heard)
		}
		ab.mu.Lock()
		defer ab.mu.Unlock()
		if v := binary.BigEndian.Uint64(ab.written[0].f[probeVersion:]); v != 3 {
			t.Errorf("A's first frame carries version %d", v)
		}
	})
}
