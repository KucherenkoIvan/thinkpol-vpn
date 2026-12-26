package path_test

import (
	"fmt"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

const slow = "slow"

// slowly runs a test of A dialing B, where the transport slow answers in 0.8 s
// and, for 2 s of every 20, in 3.2 s.
func slowly(t *testing.T, test func(t *testing.T, f *fabric)) {
	inBubble(t, memory.Datagram, func(t *testing.T, f *fabric) {
		start := time.Now()
		f.tr = memory.NewNetwork(memory.Datagram, memory.Latency(40*time.Millisecond))
		f.slow = memory.NewNetwork(memory.Stream, memory.VaryingLatency(func() time.Duration {
			if time.Since(start)%(20*time.Second) >= 18*time.Second {
				return 1600 * time.Millisecond
			}
			return 400 * time.Millisecond
		}))
		f.opts.Idle = path.Range{}
		f.opts.Links = map[string]path.LinkOptions{slow: {Timing: transport.Timing{
			WakeupLimit: 8 * time.Second, IdleCheckMin: 5 * time.Second, IdleCheckMax: 14 * time.Second,
		}}}
		f.add("A", "B")
		test(t, f)
	})
}

// keepsItsLink fails the test unless the first link is still both ends' only one.
func (f *fabric) keepsItsLink(d time.Duration, during func()) {
	f.t.Helper()
	a, _ := f.neighbor("A", "B")
	b, _ := f.neighbor("B", "A")
	during()
	for _, end := range []struct {
		at, of string
		was    path.NeighborStatus
	}{{"A", "B", a}, {"B", "A", b}} {
		if s, _ := f.neighbor(end.at, end.of); !s.Up || !s.UpSince.Equal(end.was.UpSince) || len(s.Links) != 1 {
			f.t.Errorf("%s after %v: %+v, want the link of %v", end.at, d, s, end.was.UpSince)
		}
	}
	if n := len(f.dials("A", "B/0")); n != 1 {
		f.t.Errorf("%d dials in %v, want the first alone", n, d)
	}
}

func TestASlowLinkIsKept(t *testing.T) {
	const d = 20 * time.Minute
	t.Run("idle", func(t *testing.T) {
		slowly(t, func(_ *testing.T, f *fabric) {
			f.dialEndpoints("A", "B", slow)
			f.keepsItsLink(d, func() { pass(d) })
		})
	})
	t.Run("traffic", func(t *testing.T) {
		slowly(t, func(t *testing.T, f *fabric) {
			f.dialEndpoints("A", "B", slow)
			k := f.count("A", "B")
			f.keepsItsLink(d, func() { k.during(d) })
			if lost := k.lost(); lost != 0 {
				t.Errorf("%d of %d messages lost", lost, 2*(k.n-k.from))
			}
		})
	})
	// Later than a dial may take on any other transport.
	t.Run("first answer after 9 s", func(t *testing.T) {
		slowly(t, func(_ *testing.T, f *fabric) {
			f.slow = memory.NewNetwork(memory.Stream, memory.Latency(4500*time.Millisecond))
			f.dialEndpoints("A", "B", slow)
			f.keepsItsLink(time.Minute, func() { pass(time.Minute) })
		})
	})
}

// With the slow transport last in the map's order, the traffic moves to it when
// the fast link dies and back when that returns, and the move back loses nothing.
func TestTrafficReturnsFromASlowLink(t *testing.T) {
	slowly(t, func(t *testing.T, f *fabric) {
		f.dialEndpoints("A", "B", "fast", slow)
		on := func(endpoint int) func() bool {
			return func() bool { i, _ := f.on("A", "B"); return i == endpoint }
		}
		k := f.count("A", "B")
		k.during(time.Minute)
		f.silence("A", "B/0", true)
		k.until("on the slow link", wait, on(1))
		k.during(time.Minute)
		k.from = k.n
		f.silence("A", "B/0", false)
		k.until("back on the fast link", 7*time.Minute, on(0))
		k.during(time.Minute)
		if lost := k.lost(); lost != 0 {
			t.Errorf("%d of %d messages lost", lost, 2*(k.n-k.from))
		}
		if !on(0)() {
			t.Error("not on the fast link a minute later")
		}
	})
}

// counted is traffic both ways between two adjacent nodes, a message each way a
// step, that may arrive at any time.
type counted struct {
	f       *fabric
	ends    [2]*rawBind
	to      [2]conn.Endpoint
	n, from int // lost counts the messages after from
	arrived [2]map[string]bool
}

func (f *fabric) count(x, y string) *counted {
	k := &counted{f: f, ends: [2]*rawBind{f.bind(x, peer(y, y)), f.bind(y, peer(x, x))}, arrived: [2]map[string]bool{{}, {}}}
	k.to = [2]conn.Endpoint{k.ends[0].endpoint(f.t, y), k.ends[1].endpoint(f.t, x)}
	return k
}

func (k *counted) step() {
	k.n++
	for i, e := range k.ends {
		_ = e.Send([][]byte{wgMsg(fmt.Sprint("message ", k.n))}, k.to[i])
	}
	pass(step)
	k.read()
}

func (k *counted) read() {
	for i, e := range k.ends {
		for len(e.got) > 0 {
			k.arrived[i][tagOf((<-e.got).msg)] = true
		}
	}
}

func (k *counted) during(d time.Duration) {
	for range d / step {
		k.step()
	}
}

func (k *counted) until(what string, limit time.Duration, cond func() bool) {
	k.f.t.Helper()
	for range limit / step {
		if cond() {
			return
		}
		k.step()
	}
	k.f.t.Fatalf("not within %v: %s", limit, what)
}

func (k *counted) lost() int {
	pass(10 * time.Second)
	k.read()
	lost := 0
	for i := k.from + 1; i <= k.n; i++ {
		for _, a := range k.arrived {
			if !a[fmt.Sprint("message ", i)] {
				lost++
			}
		}
	}
	return lost
}
