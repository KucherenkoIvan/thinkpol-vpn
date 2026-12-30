package path_test

import (
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

// chain is dev → ENTRY1|ENTRY2 → MID1|MID2 → EXIT, on links with delay and loss.
type chain struct {
	*fabric
	t       *testing.T
	dev     string
	d, exit *rawBind
	toExit  conn.Endpoint
	toDev   conn.Endpoint
	pathMsg func(from, to string, kind byte) bool // a path message to lose
	mu      sync.Mutex
	probes  map[string]int // path messages by the node that wrote them
}

const (
	kindOfPacket = 6
	probe        = 5
	answer       = 6
)

// eachChain runs a test with the device leading and following.
func eachChain(t *testing.T, test func(t *testing.T, c *chain)) {
	for _, dev := range []string{"D", "Z"} {
		t.Run(map[string]string{"D": "device leads", "Z": "device follows"}[dev], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { test(t, newChain(t, dev)) })
		})
	}
}

func newChain(t *testing.T, dev string) *chain {
	f := newFabric(t, memory.Datagram, memory.Latency(15*time.Millisecond))
	c := &chain{fabric: f, t: t, dev: dev, probes: map[string]int{}}
	f.add(dev, "ENTRY1", "ENTRY2", "MID1", "MID2", "EXIT")
	entries, mids := []string{"ENTRY1", "ENTRY2"}, []string{"MID1", "MID2"}
	for _, entry := range entries {
		f.dial(dev, entry)
		f.route(entry, "EXIT", mids...)
		f.route(entry, dev, dev)
		for _, mid := range mids {
			f.dial(entry, mid)
		}
	}
	for _, mid := range mids {
		f.dial(mid, "EXIT")
		f.route(mid, "EXIT", "EXIT")
		f.route(mid, dev, entries...)
	}
	c.d, c.exit = f.bind(dev, peer("EXIT", entries...)), f.bind("EXIT", peer(dev, mids...))
	c.toExit, c.toDev = c.d.endpoint(t, "EXIT"), c.exit.endpoint(t, dev)
	rng := rand.New(rand.NewPCG(1, 2))
	f.setDrop(func(from, to string, frame []byte) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(frame) == path.HeaderSize+32 && frame[0] == kindOfPacket && frame[path.HeaderSize] >= probe {
			c.probes[from]++
			if c.pathMsg != nil && c.pathMsg(from, to, frame[path.HeaderSize]) {
				return true
			}
		}
		return rng.Float64() < 0.005
	})
	return c
}

func (c *chain) lose(which func(from, to string, kind byte) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pathMsg = which
}

func (c *chain) written(by string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.probes[by]
}

type flow bool

const (
	upload   flow = false
	download flow = true // the exit speaks first, the device only answers
)

// step is one round of a request every step, each answered as it arrives. It
// reports whether an answer came back.
func (c *chain) step(dir flow) bool {
	asks, answers, to := c.d, c.exit, &c.toExit
	if dir == download {
		asks, answers, to = c.exit, c.d, &c.toDev
	}
	_ = asks.Send([][]byte{wgMsg("request")}, *to)
	pass(step)
	if r, ok := answers.drain(); ok {
		_ = answers.Send([][]byte{wgMsg("answer")}, r.ep)
	}
	pass(step)
	r, ok := asks.drain()
	if ok {
		*to = r.ep // as WireGuard does
	}
	return ok
}

// recovers returns how long it takes until ten rounds in a row are answered,
// less those.
func (c *chain) recovers(dir flow, limit time.Duration) time.Duration {
	c.t.Helper()
	start := time.Now()
	for since, run := time.Duration(0), 0; ; {
		if !c.step(dir) {
			run = 0
		} else if run++; run == 1 {
			since = time.Since(start)
		} else if run == 10 {
			if since > limit {
				c.t.Errorf("answered again after %v, want within %v", since, limit)
			}
			return since
		}
		if time.Since(start) > limit+4*time.Second {
			c.t.Fatalf("no answers within %v (device on %s, exit on %s)", limit, c.d.current("EXIT"), c.exit.current(c.dev))
		}
	}
}

func (c *chain) kill(node string, neighbors ...string) {
	for _, n := range neighbors {
		c.cutLink(node, n, true)
	}
}

// cutLink silences the link between two nodes, whoever dialed it.
func (c *chain) cutLink(a, b string, on bool) {
	c.silence(a, b, on)
	c.silence(b, a, on)
}

func TestAChainSurvivesABreakAnywhere(t *testing.T) {
	for _, tc := range []struct {
		name   string
		breaks func(c *chain)
		entry  string // the device ends up on it
		within time.Duration
	}{
		{"entry dead", func(c *chain) { c.kill("ENTRY1", c.dev, "MID1", "MID2") }, "ENTRY2", 5 * time.Second},
		{"entry cut from the device only", func(c *chain) { c.kill("ENTRY1", c.dev) }, "ENTRY2", 5 * time.Second},
		{"entry cut from both relays", func(c *chain) { c.kill("ENTRY1", "MID1", "MID2") }, "ENTRY2", 8 * time.Second},
		{"entry cut from both relays, saying nothing", func(c *chain) {
			c.kill("ENTRY1", "MID1", "MID2")
			c.lose(func(from, _ string, _ byte) bool { return from == "ENTRY1" })
		}, "ENTRY2", 9 * time.Second},
		{"relay dead", func(c *chain) { c.kill("MID1", "ENTRY1", "ENTRY2", "EXIT") }, "ENTRY1", 5 * time.Second},
		{"relay cut from the exit", func(c *chain) { c.kill("MID1", "EXIT") }, "ENTRY1", 8 * time.Second},
		{"entry cut from both relays, relay cut from the exit", func(c *chain) {
			c.kill("ENTRY1", "MID1", "MID2")
			c.kill("MID1", "EXIT")
		}, "ENTRY2", 8 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, dir := range []flow{upload, download} {
				t.Run(map[flow]string{upload: "upload", download: "download"}[dir], func(t *testing.T) {
					eachChain(t, func(t *testing.T, c *chain) {
						for range 20 {
							c.step(dir)
						}
						if hop := c.d.current("EXIT"); hop != "ENTRY1" {
							t.Fatalf("starts on %s, want ENTRY1", hop)
						}
						_, before, _ := c.d.Current(id("EXIT"))
						tc.breaks(c)
						took := c.recovers(dir, tc.within)
						t.Logf("answered again after %v", took)
						if hop := c.d.current("EXIT"); hop != tc.entry {
							t.Errorf("ends on %s, want %s", hop, tc.entry)
						}
						_, since, works := c.d.Current(id("EXIT"))
						if !works {
							t.Error("the path in use doesn't count as working")
						}
						if tc.entry == "ENTRY1" && since != before {
							t.Error("the device left an entry that still had a way on")
						}
						// It stays there: what is tried again meanwhile is probed, not
						// used.
						lost, probes := 0, c.written(c.dev)
						for range 500 {
							if !c.step(dir) {
								lost++
							}
						}
						if hop := c.d.current("EXIT"); hop != tc.entry || lost > 60 {
							t.Errorf("100 s later on %s with %d of 500 rounds lost, want %s and what the links lose", hop, lost, tc.entry)
						}
						if n := c.written(c.dev) - probes; n > 25 {
							t.Errorf("%d probes in 100 s of answered traffic", n)
						}
					})
				})
			}
		})
	}
}

// Whatever set of links is cut, and whatever was before, traffic finds the way
// that is left. One break takes under 8 s; a cut soon after another may leave
// the only way marked as failed, which takes longer.
func TestAChainFindsTheWayThatIsLeft(t *testing.T) {
	links := [][2]string{{"dev", "ENTRY1"}, {"dev", "ENTRY2"}, {"ENTRY1", "MID1"}, {"ENTRY1", "MID2"}, {"ENTRY2", "MID1"}, {"ENTRY2", "MID2"}, {"MID1", "EXIT"}, {"MID2", "EXIT"}}
	connected := func(cut []bool) bool {
		reached := map[string]bool{"dev": true}
		for i, l := range links { // in the order of the hops
			reached[l[1]] = reached[l[1]] || reached[l[0]] && !cut[i]
		}
		return reached["EXIT"]
	}
	var worst time.Duration
	for seed := range uint64(60) {
		dev, dir := []string{"D", "Z"}[seed%2], flow(seed/2%2 == 1)
		t.Run(fmt.Sprintf("%d", seed), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rng := rand.New(rand.NewPCG(seed, 0))
				c := newChain(t, dev)
				for range 10 {
					c.step(dir)
				}
				for range 5 {
					cut := make([]bool, len(links))
					for ok := false; !ok; ok = connected(cut) {
						for i := range cut {
							cut[i] = rng.Float64() < 0.35
						}
					}
					for i, l := range links {
						a, b := l[0], l[1]
						if a == "dev" {
							a = dev
						}
						c.cutLink(a, b, cut[i])
					}
					worst = max(worst, c.recovers(dir, 20*time.Second))
					for range rng.IntN(400) {
						c.step(dir)
					}
				}
			})
		})
	}
	t.Logf("at worst %v", worst)
}

// Two paths to one exit share a relay that sends the exit's traffic on through
// another, which knows no way back through the first. The relay learns to go
// straight.
func TestARelayWithNoWayBackSaysSo(t *testing.T) {
	for _, dir := range []flow{upload, download} {
		for _, dev := range []string{"D", "Z"} {
			t.Run(fmt.Sprintf("%s download %v", dev, dir), func(t *testing.T) {
				inBubble(t, memory.Datagram, func(t *testing.T, f *fabric) {
					f.add(dev, "S1", "S2", "EXIT")
					for _, l := range [][2]string{{dev, "S1"}, {dev, "S2"}, {"S1", "S2"}, {"S1", "EXIT"}, {"S2", "EXIT"}} {
						f.dial(l[0], l[1])
					}
					f.route("S1", "EXIT", "S2", "EXIT")
					f.route("S1", dev, dev)
					f.route("S2", "EXIT", "EXIT")
					f.route("S2", dev, dev)
					c := &chain{fabric: f, t: t, dev: dev, d: f.bind(dev, peer("EXIT", "S2", "S1")), exit: f.bind("EXIT", peer(dev, "S2", "S1"))}
					c.toExit, c.toDev = c.d.endpoint(t, "EXIT"), c.exit.endpoint(t, dev)
					for range 20 {
						c.step(dir)
					}
					c.cutLink(dev, "S2", true)
					t.Logf("answered again after %v", c.recovers(dir, 10*time.Second))
					lost := 0
					for range 500 {
						if !c.step(dir) {
							lost++
						}
					}
					if lost > 10 {
						t.Errorf("%d of 500 rounds lost after", lost)
					}
				})
			})
		}
	}
}

// With the exit dead there is nowhere to go. The device says so, tries rarely,
// and carries on once the exit is back.
func TestADeadExitStopsTheChainUntilItIsBack(t *testing.T) {
	eachChain(t, func(t *testing.T, c *chain) {
		for range 20 {
			c.step(upload)
		}
		c.kill("EXIT", "MID1", "MID2")
		for range 50 {
			c.step(upload)
		}
		if _, _, works := c.d.Current(id("EXIT")); works {
			t.Error("a chain to a dead exit counts as working")
		}
		before := c.written(c.dev)
		for range 300 { // a minute
			c.step(upload)
		}
		if n := c.written(c.dev) - before; n == 0 || n > 45 {
			t.Errorf("the device sent %d probes in a minute of asking a dead exit", n)
		}
		c.cutLink("EXIT", "MID1", false)
		c.cutLink("EXIT", "MID2", false)
		c.waitUp("MID1", "EXIT")
		c.waitUp("MID2", "EXIT")
		t.Logf("answered again %v after the exit's links came up", c.recovers(upload, 10*time.Second))
		if _, _, works := c.d.Current(id("EXIT")); !works {
			t.Error("the path in use doesn't count as working")
		}
	})
}

// Coming back: the first entry and relay take over again once they work, in
// one move, and nothing is lost by trying them.
func TestAChainReturnsToTheFirstMembers(t *testing.T) {
	for _, tc := range []struct {
		name string
		node string
		cut  []string
	}{
		{"entry cut from both relays", "ENTRY1", []string{"MID1", "MID2"}},
		{"relay cut from the exit", "MID1", []string{"EXIT"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachChain(t, func(t *testing.T, c *chain) {
				onFirst := func() bool {
					next, _, _ := c.node(c.d.current("EXIT")).Route(id("EXIT"))
					return c.d.current("EXIT") == "ENTRY1" && next == id("MID1")
				}
				for range 20 {
					c.step(upload)
				}
				c.kill(tc.node, tc.cut...)
				c.recovers(upload, 8*time.Second)
				for range 300 {
					c.step(upload)
				}
				for _, n := range tc.cut {
					c.cutLink(tc.node, n, false)
				}
				for _, n := range tc.cut {
					c.waitUp(tc.node, n)
				}
				start, back, moves, lost := time.Now(), time.Duration(0), 0, 0
				for was := onFirst(); time.Since(start) < 3*time.Minute; {
					if !c.step(upload) {
						lost++
					}
					if now := onFirst(); now != was {
						was, back = now, time.Since(start)
						moves++
					}
				}
				t.Logf("back after %v", back)
				if moves != 1 || back > 8*holdDown {
					t.Errorf("%d moves, the last after %v, want one within %v", moves, back, 8*holdDown)
				}
				if lost > 100 {
					t.Errorf("%d of 900 rounds lost while coming back", lost)
				}
			})
		})
	}
}

// Silence alone moves nothing: a probe asks, and any answer keeps the path.
func TestOnlyUnansweredProbesMoveTheTraffic(t *testing.T) {
	for _, tc := range []struct {
		name string
		lost byte
	}{{"probes lost", probe}, {"answers lost", answer}} {
		t.Run(tc.name, func(t *testing.T) {
			eachChain(t, func(t *testing.T, c *chain) {
				for range 20 {
					c.step(upload)
				}
				// Every other one is lost at the entry, each way: two in a row would
				// move the traffic rightly.
				n := map[string]int{}
				c.lose(func(from, to string, kind byte) bool {
					if from != "ENTRY1" || kind != tc.lost {
						return false
					}
					n[to]++
					return n[to]%2 == 1
				})
				for range 600 { // a minute of a stream nothing answers
					_ = c.d.Send([][]byte{wgMsg("one way")}, c.toExit)
					pass(step)
				}
				if hop := c.d.current("EXIT"); hop != "ENTRY1" {
					t.Errorf("a lost probe moved the traffic to %s", hop)
				}
				if c.written(c.dev) == 0 {
					t.Error("a stream nothing answers wasn't probed for")
				}
				if n := c.written("EXIT"); n > c.written(c.dev) {
					t.Errorf("the exit, which only receives, wrote %d path messages for the device's %d probes", n, c.written(c.dev))
				}
			})
		})
	}
}

// Conversations with pauses between them, each ending with a packet that needs
// no answer, look the same as without probes.
func TestQuietPathsAreNotProbed(t *testing.T) {
	eachChain(t, func(t *testing.T, c *chain) {
		for range 30 {
			for range 5 {
				c.step(upload)
				c.step(download)
			}
			// The last word is the device's acknowledgement.
			_ = c.exit.Send([][]byte{wgMsg("last data")}, c.toDev)
			pass(50 * time.Millisecond)
			if r, ok := c.d.drain(); ok {
				_ = c.d.Send([][]byte{wgMsg("last ack")}, r.ep)
			}
			pass(9 * time.Second)
			_ = c.exit.Send([][]byte{make([]byte, 32)}, c.toDev) // WireGuard's keepalive
			pass(time.Duration(rand.IntN(60)) * time.Second)
		}
		if hop := c.d.current("EXIT"); hop != "ENTRY1" {
			t.Errorf("pauses moved the traffic to %s", hop)
		}
		// A lost packet may be asked after; quiet itself isn't.
		if n := c.written(c.dev); n > 3 {
			t.Errorf("%d probes across 30 pauses", n)
		}
	})
}

// A relay that refuses to forward, both ends sending: both leave it at the same
// time and meet on the other one.
func TestBothEndsLeaveARelayAtOnce(t *testing.T) {
	inBubble(t, memory.Datagram, func(t *testing.T, f *fabric) {
		a, b := twoRelays(t, f, r1r2, r1r2)
		toA, toB := b.endpoint(t, "A"), a.endpoint(t, "B")
		pingPong(t, a, b, toB, "before")
		r1 := f.node("R1")
		r1.table.Routes = nil
		r1.Update(r1.table)
		var took time.Duration
		during(20*time.Second, func() {
			_ = a.Send([][]byte{wgMsg("from A")}, toB)
			_ = b.Send([][]byte{wgMsg("from B")}, toA)
			synctest.Wait() // else a packet counts in this step or the next
			ra, okA := a.drain()
			rb, okB := b.drain()
			if okA {
				toB = ra.ep
			}
			if okB {
				toA = rb.ep
			}
			if !okA || !okB {
				took += step
			}
		})
		t.Logf("%v without one of the directions", took)
		if a.current("B") != "R2" || b.current("A") != "R2" || took > 5*time.Second {
			t.Errorf("A on %s, B on %s, %v lost, want both on R2 within 5 s", a.current("B"), b.current("A"), took)
		}
	})
}

// A path message moves traffic, so a neighbor's in another node's name does
// nothing.
func TestAForgedPathMessageMovesNothing(t *testing.T) {
	inBubble(t, memory.Datagram, func(t *testing.T, f *fabric) {
		a, b := twoRelays(t, f, r1r2, r1r2)
		toB := a.endpoint(t, "B")
		pingPong(t, a, b, toB, "before")
		f.add("E")
		evil := f.rawLink("E", "R1")
		for _, kind := range []byte{5, 6, 7} {
			for _, ends := range [][2]string{{"A", "B"}, {"B", "A"}} {
				m := make([]byte, 32)
				m[0] = kind
				if err := evil.WritePacket(packet(8, ends[0], ends[1], m)); err != nil {
					t.Fatal(err)
				}
			}
		}
		synctest.Wait()
		if n := f.node("R1").Counters().Spoofed; n != 4 {
			t.Errorf("the relay dropped %d of 4 forged answers", n)
		}
		if aHop, bHop := pingPong(t, a, b, toB, "after"); aHop != "R1" || bHop != "R1" {
			t.Errorf("A on %s, B on %s, want R1", aHop, bHop)
		}
	})
}
