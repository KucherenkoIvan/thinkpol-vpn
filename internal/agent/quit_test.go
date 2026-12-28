package agent

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
)

// ended is how the node's adapter ended.
func (d *deviceNode) ended(t *testing.T) error {
	t.Helper()
	synctest.Wait()
	select {
	case err := <-d.done:
		d.done <- nil // for the cleanup
		return err
	default:
		t.Fatal("the node runs on")
		return nil
	}
}

// A Quit ends the node from any state it is in, with the kill switch off and gone
// and the tunnel down, and the next start comes up the same. So does leaving the space, but
// that the machine is in none then.
func TestQuitLeavesTheHostAsItWas(t *testing.T) {
	t.Run("quit", func(t *testing.T) { leavesTheHostAsItWas(t, (*Node).Quit, ErrQuit) })
	t.Run("leave", func(t *testing.T) { leavesTheHostAsItWas(t, (*Node).Leave, ErrRestart) })
}

func leavesTheHostAsItWas(t *testing.T, quit func(*Node, context.Context) error, end error) {
	connect := func(t *testing.T, _ *testSpace, d *deviceNode, _ *memKillSwitches) {
		if err := d.node.Connect(context.Background()); err != nil {
			t.Fatal(err)
		}
		d.tunnel(t, domain.ConnectionRunning)
	}
	for name, tc := range map[string]struct {
		opts []deviceOpt
		in   func(t *testing.T, s *testSpace, d *deviceNode, host *memKillSwitches)
	}{
		"connected":    {in: connect},
		"disconnected": {in: func(*testing.T, *testSpace, *deviceNode, *memKillSwitches) {}},
		"with a program that doesn't start": {[]deviceOpt{{prepare: func(c *Config, _ *Platform) { c.Programs = map[string]string{"pigeon": "/nonexistent"} }}},
			func(t *testing.T, _ *testSpace, d *deviceNode, _ *memKillSwitches) {
				soon(t, func() bool { return !programsEnded(d.node) })
			}},
		// Its kill switch is in place while the connection is meant up, whatever
		// the toggle, and here can't be renewed.
		"split tunnel off, applying fails": {[]deviceOpt{withSplitTunnel(rules.SplitTunnelOff)}, func(t *testing.T, s *testSpace, d *deviceNode, host *memKillSwitches) {
			connect(t, s, d, host)
			host.failWith(errors.New("nftables says no"))
		}},
		"removed from its space": {in: func(t *testing.T, s *testSpace, d *deviceNode, _ *memKillSwitches) {
			d.maps <- s.buildWithout(t, 2, s.b)
			soon(t, func() bool { return d.node.Status().Removed })
		}},
		"a server by its map": {in: func(t *testing.T, s *testSpace, d *deviceNode, _ *memKillSwitches) {
			d.maps <- s.buildWithout(t, 2, s.b)
			soon(t, func() bool { return d.node.Status().Removed })
			d.maps <- s.buildBoth(t, 3, bRelays)
			soon(t, func() bool { return d.node.Status().IsolationMismatch })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTestSpace(t)
				_, reg := memoryRegistry(t, program.New("pigeon"))
				startNode(t, reg, s.a, s.verified(t, 1))
				host, record := &memKillSwitches{}, &memConnectRecord{}
				b := startDevice(t, s, reg, false, append(tc.opts, withKillSwitch(host, nil), deviceOpt{prepare: func(c *Config, p *Platform) { c.Service, p.ConnectRecord = true, record }})...)
				if err := b.node.SetKillSwitch(context.Background(), true); err != nil {
					t.Fatal(err)
				}
				tc.in(t, s, b, host)
				if host.rules() == nil {
					t.Fatal("no kill switch to quit with")
				}

				gone, cancel := context.WithCancel(context.Background())
				cancel() // the caller doesn't wait
				if err := quit(b.node, gone); err != nil {
					t.Fatal(err)
				}
				if err := b.ended(t); !errors.Is(err, end) {
					t.Fatalf("ended with %v", err)
				}
				if OutsideSpace(b.node.cfg) != (end == ErrRestart) {
					t.Errorf("in no space: %v", OutsideSpace(b.node.cfg))
				}
				if host.rules() != nil || b.node.Status().Connection == domain.ConnectionRunning {
					t.Errorf("left: kill switch %+v, tunnel %v", host.rules(), b.node.Status().Connection)
				}
				if !programsEnded(b.node) {
					t.Errorf("its programs go on: %+v", b.node.Status().Plugins)
				}
				if up, ok, _ := record.Load(); up || !ok {
					t.Error("the next start connects")
				}
				if p := domain.Settle(storedChoices(t, b.node.cfg), domain.Choices{KillSwitch: new(true)}, domain.Choices{}); p.KillSwitch {
					t.Errorf("the next start's preferences: %v", p)
				}
				if err := quit(b.node, gone); !errors.Is(err, domain.ErrNotRunning) {
					t.Errorf("a second quit: %v", err)
				}
			})
		})
	}
}

// A service told to stop as its member leaves stops: it doesn't go on in no space.
func TestAStopWhileLeavingStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &memKillSwitches{}
		b := startDevice(t, s, reg, true, withKillSwitch(host, nil))
		b.tunnel(t, domain.ConnectionRunning)
		if err := b.node.SetKillSwitch(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		synctest.Wait() // or the node may still be at the switch, and stops before it takes the leaving
		host.slowBy(time.Second)
		time.AfterFunc(time.Second/2, b.stop)
		if err := b.node.Leave(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := b.ended(t); err != nil || !OutsideSpace(b.node.cfg) {
			t.Errorf("ended with %v, in no space %v", err, OutsideSpace(b.node.cfg))
		}
	})
}

// programsEnded is whether nothing is said of any program.
func programsEnded(n *Node) bool {
	return !slices.ContainsFunc(n.Status().Plugins, func(p PluginStatus) bool { return p != PluginStatus{Transport: p.Transport} })
}

// What can't be put back keeps the service running: a kill switch that stays would
// block the machine with nothing left to remove it, so the tunnel stays up too.
func TestAQuitThatCantLeaveTheHostRunsOn(t *testing.T) {
	for _, p := range []rules.SplitTunnel{rules.SplitTunnelSpace, rules.SplitTunnelOff} { // off: under the crash posture
		t.Run(p.String(), func(t *testing.T) { quitCantLeaveTheHost(t, p) })
	}
}

func quitCantLeaveTheHost(t *testing.T, split rules.SplitTunnel) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &memKillSwitches{}
		var failDNS error
		b := startDevice(t, s, reg, false, withSplitTunnel(split), withKillSwitch(host, nil), deviceOpt{prepare: func(c *Config, p *Platform) {
			c.Service, p.RestoreDNS = true, func() error { return failDNS }
		}})
		ctx := context.Background()
		if err := errors.Join(b.node.SetKillSwitch(ctx, true), b.node.Connect(ctx)); err != nil {
			t.Fatal(err)
		}
		b.tunnel(t, domain.ConnectionRunning)

		host.failCloseWith(errors.New("nftables says no"))
		var stuck *domain.KillSwitchNotEnforcedError
		if err := b.node.Quit(ctx); !errors.As(err, &stuck) || stuck.Reason != domain.KillSwitchRemoveFailed {
			t.Fatalf("with a kill switch that stays: %v", err)
		}
		b.tunnel(t, domain.ConnectionRunning)
		if up, _, _ := b.node.plat.ConnectRecord.Load(); !up || host.rules() == nil {
			t.Errorf("connected: the next start is %v, the kill switch in place %+v", up, host.rules())
		}

		host.failCloseWith(nil)
		failDNS = errors.New("resolved says no")
		var left *domain.HostNotRestoredError
		if err := b.node.Quit(ctx); !errors.As(err, &left) || !slices.Equal(left.Left, []string{"dns"}) {
			t.Fatalf("with a resolver configuration that stays: %v", err)
		}
		b.tunnel(t, domain.ConnectionStopped)
		if host.rules() != nil {
			t.Error("the kill switch stays")
		}

		failDNS = nil
		if err := b.node.Quit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := b.ended(t); !errors.Is(err, ErrQuit) {
			t.Fatalf("ended with %v", err)
		}
	})
}

// A start that fails time and again leaves a member one way out: the quit it doesn't
// take makes the next start a disconnected one, which takes it.
func TestAQuitDuringAStartThatFailsHoldsForTheNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		record := &memConnectRecord{}
		if err := record.Save(true); err != nil {
			t.Fatal(err)
		}
		quit := make(chan error, 1)
		b := startDevice(t, s, reg, true, deviceOpt{prepare: func(c *Config, p *Platform) {
			c.Service, p.ConnectRecord = true, record
		}, node: func(n *Node) {
			n.plat.NewTUN = func(string, int) (wgtun.Device, error) {
				go func() { quit <- n.Quit(context.Background()) }()
				bubble.Sleep(time.Millisecond) // until the quit waits for the node
				return nil, errors.New("no TUN")
			}
		}})
		if err := <-quit; !errors.Is(err, domain.ErrNotRunning) {
			t.Fatalf("the quit: %v", err)
		}
		if err := b.ended(t); err == nil || errors.Is(err, ErrQuit) {
			t.Fatalf("ended with %v", err)
		}
		if up, _, _ := record.Load(); up {
			t.Error("the next start connects, and fails again")
		}
	})
}

// A toggle that a Quit overtakes is for the next start: it puts nothing back on a
// host nothing would clear.
func TestAToggleDuringAQuitPutsNothingBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		host := &memKillSwitches{}
		var quitting atomic.Bool
		toggled := make(chan error, 1)
		b := startDevice(t, s, reg, false, withKillSwitch(host, nil), deviceOpt{node: func(n *Node) {
			n.plat.RestoreDNS = func() error {
				if quitting.Load() {
					go func() { toggled <- n.SetKillSwitch(context.Background(), true) }()
					bubble.Sleep(time.Millisecond) // until the toggle waits for the node
				}
				return nil
			}
		}})
		b.tunnel(t, domain.ConnectionStopped)
		quitting.Store(true)
		if err := b.node.Quit(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := <-toggled; !errors.Is(err, domain.ErrNotRunning) {
			t.Errorf("the toggle: %v", err)
		}
		if host.rules() != nil {
			t.Error("a kill switch with no service to remove it")
		}
	})
}

// Whoever waits for an approval quits and goes on with the same link later.
func TestQuitWhileJoining(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		quit := func() {
			t.Helper()
			if err := m.n.Quit(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := <-m.done; !errors.Is(err, ErrQuit) {
				t.Fatalf("ended with %v", err)
			}
		}
		m.start()
		quit() // no link yet
		m.start()
		m.join(s)
		code := m.reaches(domain.JoinWaiting).JoinCode
		quit()
		m.start()
		if again := m.reaches(domain.JoinWaiting).JoinCode; again != code {
			t.Errorf("the code was %s, now %s", code, again)
		}
		s.publish(s.request())
		m.reaches(domain.JoinJoined)
		if err := m.n.Quit(context.Background()); !errors.Is(err, domain.ErrNotRunning) {
			t.Errorf("once joined: %v", err)
		}
		m.joined(s)
	})
}
