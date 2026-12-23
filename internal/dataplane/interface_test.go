package dataplane_test

import (
	"context"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/tuntest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

// fakeInterface records the configurations applied to the overlay's
// interface; failing makes the next calls fail.
type fakeInterface struct {
	mu      sync.Mutex
	applied []dataplane.InterfaceConfig
	failing int
}

func (f *fakeInterface) Apply(_ context.Context, c dataplane.InterfaceConfig) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, c)
	if f.failing > 0 {
		f.failing--
		return errKernel
	}
	return nil
}

func (f *fakeInterface) fail(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failing = n
}

func (f *fakeInterface) calls() []dataplane.InterfaceConfig {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.applied)
}

func (f *fakeInterface) Close() error { return nil }

// linkTUN is a virtual TUN whose link events the test sends.
type linkTUN struct {
	tun.Device
	events chan tun.Event
	once   sync.Once
}

func (l *linkTUN) Events() <-chan tun.Event { return l.events }

func (l *linkTUN) Close() error {
	err := l.Device.Close()
	l.once.Do(func() { close(l.events) })
	return err
}

// startLinkEngine starts device-a's engine on a virtual TUN whose link
// events the test sends, with a fake interface.
func startLinkEngine(t *testing.T) (*dataplane.Engine, *node, *linkTUN, *fakeInterface) {
	t.Helper()
	a, _, _ := m0()
	reg, err := transport.NewRegistry(memory.NewNetwork(memory.Datagram))
	if err != nil {
		t.Fatal(err)
	}
	dev := &linkTUN{Device: tuntest.NewChannelTUN().TUN(), events: make(chan tun.Event, 8)}
	ifc := &fakeInterface{}
	e, err := dataplane.NewEngine(dataplane.EngineConfig{
		ID: a.id, Space: testSpace, WireGuardKey: a.key, Registry: reg, TUN: dev, Interface: ifc, Path: fastPaths,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e, a, dev, ifc
}

// reapplyRetry is longer than a failed re-apply waits before its next try, and
// shorter than two tries.
const reapplyRetry = 6 * time.Second

func called(t *testing.T, ifc *fakeInterface, n int, why string) []dataplane.InterfaceConfig {
	t.Helper()
	c := ifc.calls()
	if len(c) != n {
		t.Fatalf("%s: %d calls to the interface, want %d: %+v", why, len(c), n, c)
	}
	return c
}

// A re-apply that a link event set off carries the configuration of an Apply
// that came since, not the one in place when the event came.
func TestAReapplyCarriesTheConfigurationOfAnApplyRacingIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, a, dev, ifc := startLinkEngine(t)
		if err := e.Apply(context.Background(), a.section); err != nil {
			t.Fatal(err)
		}
		next := a.section
		next.Node.IPv4 = netip.MustParseAddr("100.64.0.9")
		dev.events <- tun.EventUp
		synctest.Wait() // the re-apply waits for the bounce to end
		if err := e.Apply(context.Background(), next); err != nil {
			t.Fatal(err)
		}
		bubble.Pass(time.Second)
		calls := called(t, ifc, 3, "two Applies and a link event")
		want := netip.MustParsePrefix("100.64.0.9/16")
		if got := calls[1]; !got.Up || !slices.Contains(got.Addrs, want) {
			t.Fatalf("Apply configured %+v, want %v", got, want)
		}
		if got := calls[2]; got.Up || !slices.Contains(got.Addrs, want) {
			t.Fatalf("re-applied %+v, want the new section's %v", got, want)
		}
	})
}

// A re-apply that fails is retried while the link is up; a link that goes
// down stops the retries until it comes up again. Only successes are counted.
func TestAFailedReapplyIsRetriedWhileTheLinkIsUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, a, dev, ifc := startLinkEngine(t)
		if err := e.Apply(context.Background(), a.section); err != nil {
			t.Fatal(err)
		}
		reapplied := func(want uint64) {
			t.Helper()
			if got := e.Status().InterfaceReapplies; got != want {
				t.Fatalf("status counts %d re-applies, want %d", got, want)
			}
		}

		ifc.fail(1)
		dev.events <- tun.EventUp
		bubble.Pass(time.Second)
		called(t, ifc, 2, "a re-apply that failed")
		reapplied(0)
		bubble.Pass(reapplyRetry)
		called(t, ifc, 3, "its retry")
		reapplied(1)

		ifc.fail(1 << 20)
		dev.events <- tun.EventUp
		bubble.Pass(time.Second)
		called(t, ifc, 4, "a re-apply that failed again")
		bubble.Pass(reapplyRetry)
		called(t, ifc, 5, "its retry")
		dev.events <- tun.EventDown
		bubble.Pass(time.Minute)
		called(t, ifc, 5, "the link is down")

		ifc.fail(0)
		dev.events <- tun.EventUp
		bubble.Pass(time.Second)
		called(t, ifc, 6, "the link is up again")
		reapplied(2)
	})
}

// A TUN whose link goes down and comes back gets its addresses and MTU
// re-applied once per bounce, without a new map; a link that goes down
// alone is left alone.
func TestALinkBounceReappliesTheInterface(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, a, dev, ifc := startLinkEngine(t)
		if err := e.Apply(context.Background(), a.section); err != nil {
			t.Fatal(err)
		}
		want := called(t, ifc, 1, "an Apply")[0]
		if !want.Up || want.MTU == 0 || len(want.Addrs) != 2 {
			t.Fatalf("Apply configured %+v, want both addresses, an MTU and the link up", want)
		}

		// A bounce can be several events, less than a debounce apart.
		for range 3 {
			dev.events <- tun.EventDown
			dev.events <- tun.EventUp
			bubble.Pass(50 * time.Millisecond)
		}
		bubble.Pass(time.Minute)
		got := called(t, ifc, 2, "one bounce")[1]
		again := want
		again.Up = false // the link is up already, and a link that went down again stays down
		if got.Name != again.Name || got.MTU != again.MTU || got.Up || !slices.Equal(got.Addrs, again.Addrs) {
			t.Fatalf("re-applied %+v, want %+v", got, again)
		}
		if n := e.Status().InterfaceReapplies; n != 1 {
			t.Fatalf("status counts %d re-applies, want 1", n)
		}

		// Down alone: nothing to put back until it comes up.
		dev.events <- tun.EventDown
		bubble.Pass(time.Minute)
		called(t, ifc, 2, "a link that went down")
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
		called(t, ifc, 2, "closing")
	})
}

// A link event before the first Apply has nothing to re-apply.
func TestALinkEventBeforeTheFirstApplyChangesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _, dev, ifc := startLinkEngine(t)
		dev.events <- tun.EventUp
		bubble.Pass(time.Minute)
		called(t, ifc, 0, "no Apply yet")
		if n := e.Status().InterfaceReapplies; n != 0 {
			t.Fatalf("status counts %d re-applies before any Apply", n)
		}
	})
}
