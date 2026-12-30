package path_test

import (
	"context"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

// delayedLink holds each packet the dialer writes for the link's whole round
// trip, in order: round trips are all these tests look at.
type delayedLink struct {
	transport.Link
	wire  chan heldPacket
	done  chan struct{}
	once  sync.Once
	delay func() time.Duration
	last  time.Time
}

type heldPacket struct {
	p   []byte
	due time.Time
}

func (d *delayedLink) carry() {
	for {
		select {
		case <-d.done:
			return
		case h := <-d.wire:
			select {
			case <-d.done:
				return
			case <-time.After(time.Until(h.due)):
				_ = d.Link.WritePacket(h.p)
			}
		}
	}
}

func (d *delayedLink) WritePacket(p []byte) error {
	if due := time.Now().Add(d.delay()); due.After(d.last) {
		d.last = due
	}
	select {
	case d.wire <- heldPacket{slices.Clone(p), d.last}:
	default: // full: lost
	}
	return nil
}

func (d *delayedLink) Close() error {
	d.once.Do(func() { close(d.done) })
	return d.Link.Close()
}

type delayedDialer struct {
	silenceable
	delay func() time.Duration
}

func (d *delayedDialer) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	l, err := d.silenceable.Dial(ctx, endpoint, cfg)
	if err != nil {
		return nil, err
	}
	dl := &delayedLink{Link: l, wire: make(chan heldPacket, 4096), done: make(chan struct{}), delay: d.delay}
	go dl.carry()
	return dl, nil
}

const ms = time.Millisecond

type trips [2]time.Duration // through ENTRY1 and through ENTRY2

// entries is dev → ENTRY1|ENTRY2 → EXIT, or with a relay both entries share, dev →
// ENTRY1|ENTRY2 → MID → EXIT. The device has asked for the fastest.
type entries struct {
	*fabric
	t        *testing.T
	dev      string
	shared   bool
	d, exit  *rawBind
	exitAt   conn.Endpoint
	entry    string // in use
	moves    int
	mu       sync.Mutex
	rtt      map[string]time.Duration // "from>to"
	jitter   time.Duration            // of the device's links
	rng      *rand.Rand
	measures int // probes that only measure, as the device writes them
}

// newEntries: near and far are the round trips to the entries, and from them on.
func newEntries(t *testing.T, seed uint64, dev string, shared bool, near, far trips, jitter time.Duration) *entries {
	f := newFabric(t, memory.Datagram)
	e := &entries{
		fabric: f, t: t, dev: dev, shared: shared, rtt: map[string]time.Duration{}, jitter: jitter,
		rng: rand.New(rand.NewPCG(seed, 4)), entry: "ENTRY1",
	}
	f.add(dev, "ENTRY1", "ENTRY2", "MID", "EXIT")
	next, back := "EXIT", r1r2Entries
	if shared {
		next, back = "MID", []string{"MID"}
		e.connect("MID", "EXIT")
		f.route("MID", "EXIT", "EXIT")
		mid := f.node("MID")
		mid.table.Routes = append(mid.table.Routes, path.Route{Destination: id(dev), NextHops: []path.NodeID{id("ENTRY1"), id("ENTRY2")}, Follow: true})
		mid.Update(mid.table)
	}
	e.trips(near, far)
	for _, hop := range r1r2Entries {
		e.connect(dev, hop)
		e.connect(hop, next)
		f.route(hop, "EXIT", next)
		f.route(hop, dev, dev)
	}
	follower := peer(dev, back...)
	follower.Follow = true
	e.d, e.exit = f.bind(dev, e.toExit()), f.bind("EXIT", follower)
	e.exitAt = e.d.endpoint(t, "EXIT")
	f.setDrop(func(from, _ string, frame []byte) bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		if from == dev && len(frame) == path.HeaderSize+32 && frame[path.HeaderSize] == probe && frame[path.HeaderSize+12] != 0 {
			e.measures++
			return e.rng.Float64() < 0.1
		}
		return false
	})
	return e
}

var r1r2Entries = []string{"ENTRY1", "ENTRY2"}

// toExit is the device's peer as the map has it.
func (e *entries) toExit() path.Peer {
	p := peer("EXIT", r1r2Entries...)
	p.Fastest = true
	return p
}

func (e *entries) trips(near, far trips) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i, hop := range r1r2Entries {
		e.rtt[e.dev+">"+hop], e.rtt[hop+">MID"], e.rtt[hop+">EXIT"] = near[i], far[i], far[i]
	}
}

func (e *entries) connect(from, to string) {
	secret := e.accept(to, from, transport.SpaceID{})
	n := e.node(from)
	n.table.Links = append(n.table.Links, path.Link{Node: id(to), Endpoints: []path.Endpoint{{
		Transport: memory.Name, Address: to, Config: transport.DialConfig{Credential: secret},
		Dialer: &delayedDialer{silenceable{f: e.fabric, from: from, to: to}, func() time.Duration {
			e.mu.Lock()
			defer e.mu.Unlock()
			d := e.rtt[from+">"+to]
			if from == e.dev && e.jitter > 0 {
				d += time.Duration(e.rng.Int64N(int64(e.jitter)))
				if e.rng.Float64() < 0.1 {
					d += 200 * ms // now and then a packet gets stuck
				}
			}
			return d
		}},
	}}})
	n.Update(n.table)
	e.waitUp(from, to)
}

func (e *entries) measured() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.measures
}

// run sends a request every step for d; the exit answers each at once. It
// returns the median round trip of a request, and when the device last moved.
func (e *entries) run(d time.Duration) (trip, moved time.Duration) {
	start, stop, done := time.Now(), make(chan struct{}), make(chan struct{})
	var took []time.Duration
	var mu sync.Mutex
	go func() {
		defer close(done)
		for {
			select {
			case r := <-e.exit.got:
				_ = e.exit.Send([][]byte{r.msg}, r.ep)
			case r := <-e.d.got:
				at, _ := strconv.ParseInt(tagOf(r.msg), 10, 64)
				mu.Lock()
				e.exitAt = r.ep
				took = append(took, time.Since(start)-time.Duration(at))
				mu.Unlock()
			case <-stop:
				return
			}
		}
	}()
	during(d, func() {
		mu.Lock()
		to := e.exitAt
		mu.Unlock()
		_ = e.d.Send([][]byte{wgMsg(strconv.FormatInt(int64(time.Since(start)), 10))}, to)
		if now := e.d.current("EXIT"); now != e.entry {
			e.entry, moved = now, time.Since(start)
			e.moves++
		}
	})
	pass(time.Second)
	close(stop)
	<-done
	if len(took) == 0 {
		e.t.Fatal("nothing came back")
	}
	slices.Sort(took)
	return took[len(took)/2], moved
}

// on checks that every node that has a choice sends through entry.
func (e *entries) on(entry string) {
	e.t.Helper()
	back := e.exit.current(e.dev)
	if e.shared {
		hop, _, _ := e.node("MID").Route(id(e.dev))
		back = string(trimID(hop))
	}
	if to := e.d.current("EXIT"); to != entry || back != entry {
		e.t.Errorf("the device sends through %s and gets its answers through %s, want %s", to, back, entry)
	}
}

func eachEntries(t *testing.T, test func(t *testing.T, dev string, shared bool)) {
	for _, dev := range []string{"D", "Z"} { // below and above the exit's id
		for name, shared := range map[string]bool{"entries to the exit": false, "a relay in between": true} {
			t.Run(dev+" "+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { test(t, dev, shared) })
			})
		}
	}
}

// The near entry has the slow way on. The device leaves it soon after
// connecting, stays on the other, and measures no more.
func TestADeviceStartsOnTheFastestEntry(t *testing.T) {
	eachEntries(t, func(t *testing.T, dev string, shared bool) {
		var worst time.Duration
		for seed := range uint64(10) {
			e := newEntries(t, seed, dev, shared, trips{10 * ms, 40 * ms}, trips{150 * ms, 20 * ms}, 10*ms)
			_, moved := e.run(5 * time.Second)
			worst = max(worst, moved)
			e.on("ENTRY2")
			before := e.measured()
			trip, _ := e.run(2 * time.Minute)
			e.on("ENTRY2")
			if e.moves != 1 || trip > 80*ms {
				t.Errorf("%d moves and %v a round trip, want one move and about 65 ms", e.moves, trip)
			}
			if n := e.measured() - before; n != 0 {
				t.Errorf("%d measuring probes after the start", n)
			}
		}
		t.Logf("on the fastest within %v", worst)
	})
}

func TestEqualEntriesWithJitterStayInOrder(t *testing.T) {
	eachEntries(t, func(t *testing.T, dev string, shared bool) {
		moves := 0
		const tries = 100
		for seed := range uint64(tries) {
			e := newEntries(t, seed, dev, shared, trips{40 * ms, 40 * ms}, trips{20 * ms, 20 * ms}, 30*ms)
			e.run(4 * time.Second)
			if moves += e.moves; e.moves > 1 {
				t.Errorf("%d moves in one start", e.moves)
			}
		}
		t.Logf("%d of %d starts moved", moves, tries)
		if moves > tries/10 { // one or two in 100 do
			t.Errorf("%d of %d starts moved between equal entries", moves, tries)
		}
	})
}

// Every link breaks with the network it was dialed on. On the next one the
// other entry is the fast one.
func TestTheEntryIsPickedAgainAfterTheNetworkChanged(t *testing.T) {
	eachEntries(t, func(t *testing.T, dev string, shared bool) {
		e := newEntries(t, 1, dev, shared, trips{10 * ms, 60 * ms}, trips{20 * ms, 20 * ms}, 0)
		e.run(10 * time.Second)
		e.on("ENTRY1")
		for _, hop := range r1r2Entries {
			e.silence(dev, hop, true)
		}
		pass(10 * time.Second)
		e.trips(trips{100 * ms, 20 * ms}, trips{20 * ms, 20 * ms})
		for _, hop := range r1r2Entries {
			e.silence(dev, hop, false)
		}
		for _, hop := range r1r2Entries {
			e.waitUp(dev, hop)
		}
		_, moved := e.run(5 * time.Second)
		t.Logf("moved %v after the links were up", moved)
		e.on("ENTRY2")
	})
}

// The relay still answers through the entry of the device's last session.
func TestTheEntryIsPickedAgainAfterARestart(t *testing.T) {
	eachEntries(t, func(t *testing.T, dev string, shared bool) {
		for name, tc := range map[string]struct {
			near trips
			want string
		}{"the same is fastest": {trips{100 * ms, 20 * ms}, "ENTRY2"}, "the first is now": {trips{20 * ms, 100 * ms}, "ENTRY1"}} {
			for seed := range uint64(5) {
				e := newEntries(t, seed, dev, shared, trips{100 * ms, 20 * ms}, trips{20 * ms, 20 * ms}, 0)
				e.run(5 * time.Second)
				e.on("ENTRY2")
				e.trips(tc.near, trips{20 * ms, 20 * ms})
				e.d.Release()
				_ = e.d.Close()
				e.d, e.entry, e.moves = e.bind(dev, e.toExit()), "ENTRY1", 0
				e.exitAt = e.d.endpoint(t, "EXIT")
				e.run(time.Minute)
				e.on(tc.want)
				if want := map[string]int{"ENTRY1": 0, "ENTRY2": 1}[tc.want]; e.moves != want {
					t.Errorf("%s: %d moves, want %d", name, e.moves, want)
				}
			}
		}
	})
}

// The slower entry's link is up first and takes the traffic, but only until the
// other's is.
func TestTheFastestEntryMayComeUpLast(t *testing.T) {
	eachEntries(t, func(t *testing.T, dev string, shared bool) {
		e := newEntries(t, 1, dev, shared, trips{20 * ms, 100 * ms}, trips{20 * ms, 20 * ms}, 0)
		for _, hop := range r1r2Entries {
			e.silence(dev, hop, true)
		}
		pass(10 * time.Second)
		e.silence(dev, "ENTRY2", false)
		e.waitUp(dev, "ENTRY2")
		e.run(time.Second)
		e.on("ENTRY2")
		e.silence(dev, "ENTRY1", false)
		e.waitUp(dev, "ENTRY1")
		e.run(4 * time.Second)
		e.on("ENTRY1")
	})
}

// Failover goes on from the fastest entry, through a map applied again too.
func TestTheFastestEntryDiesAndComesBack(t *testing.T) {
	eachEntries(t, func(t *testing.T, dev string, shared bool) {
		e := newEntries(t, 1, dev, shared, trips{100 * ms, 20 * ms}, trips{20 * ms, 20 * ms}, 0)
		e.run(5 * time.Second)
		e.on("ENTRY2")
		if err := e.d.SetPeers([]path.Peer{e.toExit()}); err != nil {
			t.Fatal(err)
		}
		e.run(time.Minute)
		e.on("ENTRY2")
		e.silence(dev, "ENTRY2", true)
		_, away := e.run(10 * time.Second)
		e.on("ENTRY1")
		e.run(time.Minute)
		e.silence(dev, "ENTRY2", false)
		_, back := e.run(2 * time.Minute)
		e.on("ENTRY2")
		t.Logf("away after %v, back after %v", away, back)
		if back < holdDown {
			t.Error("back before the hold-down")
		}
		if e.moves != 3 {
			t.Errorf("%d moves, want 3", e.moves)
		}
		if dev == "Z" { // it now follows the exit, and stays where it is
			return
		}
		plain := e.toExit()
		plain.Fastest = false
		if err := e.d.SetPeers([]path.Peer{plain}); err != nil {
			t.Fatal(err)
		}
		e.run(time.Minute)
		if hop := e.d.current("EXIT"); hop != "ENTRY1" {
			t.Errorf("on %s once the map no longer asks for the fastest, want the first of the list", hop)
		}
	})
}

func TestAQuietTunnelIsNotMeasured(t *testing.T) {
	eachEntries(t, func(t *testing.T, dev string, shared bool) {
		e := newEntries(t, 1, dev, shared, trips{40 * ms, 40 * ms}, trips{20 * ms, 20 * ms}, 0)
		for range 60 {
			pass(time.Minute)
			_ = e.d.Send([][]byte{make([]byte, 32)}, e.exitAt) // WireGuard's keepalive
		}
		if n := e.measured(); n != 0 {
			t.Errorf("%d probes in a quiet hour", n)
		}
	})
}
