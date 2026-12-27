//go:build linux && !android

package supervisor_test

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// The worker reaches an address learned from a peer only while it is granted, at that
// port and from its own, by the uplink although members leave by another interface;
// and what a dead worker held is gone.
func TestDirectWays(t *testing.T) {
	needsLab(t)
	for _, mode := range []supervisor.Isolation{supervisor.IsolationSupervisor, supervisor.IsolationContainer} {
		t.Run(string(mode), func(t *testing.T) { testDirectWays(t, mode) })
	}
}

func testDirectWays(t *testing.T, mode supervisor.Isolation) {
	inet, _ := labInternet(t)
	at, otherPort := listenIn(t, inet, probePort+1), listenIn(t, inet, probePort)
	opts := exitInterfaceOptions(t, mode)
	opts.Backoff = supervisor.Backoff{Initial: time.Hour, Max: time.Hour, ResetAfter: time.Hour}
	exit := &arrivals{}
	exit.openExit(t)
	s, err := supervisor.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(); _, _ = supervisor.ClearLeftovers(opts) })

	learned := netip.AddrPortFrom(blockedPrivate, probePort+1)
	space := supervisor.Space{
		ID: netmap.NewSpaceID(), Egress: supervisor.EgressGrant{IPv4: true, IPv6: true},
		Networks: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10")},
	}
	configure := func(lines ...string) {
		t.Helper()
		space.Config = []byte(strings.Join(lines, "\n"))
		if err := s.SetSpaces([]supervisor.Space{space}); err != nil {
			t.Fatal(err)
		}
	}
	awaitLine := func(want string) {
		t.Helper()
		supervisor.Await(t, 15*time.Second, want, func() error {
			if lines := probeLines(s, space.ID); !slices.Contains(lines, want) {
				return errors.New(strings.Join(lines, "\n"))
			}
			return nil
		})
	}
	tagged := func(tag string) string { return "space=" + space.ID.String() + "#" + tag }

	refused := []string{
		upFar4.String() + ":5000", // the machine's network
		"169.254.100.1:5000", "100.64.0.9:5000", metadata4.String() + ":5000", blockedPrivate.String() + ":53",
	}
	sends := []string{
		learned.String() + "#direct",
		netip.AddrPortFrom(blockedPrivate, probePort).String() + "#other",
	}
	configure(append([]string{"direct=" + learned.String()}, sends...)...)
	worker := waitReady(t, s, space.ID)[0]
	awaitLine(fmt.Sprintf("direct %v granted=true", learned))
	supervisor.Await(t, 10*time.Second, "the worker at the learned address", func() error {
		if !at.from(upRoot4, tagged("direct")) {
			return errors.New("not yet")
		}
		return nil
	})
	if got := otherPort.list(); len(got) > 0 {
		t.Errorf("left for a port that wasn't granted: %q", got)
	}

	// A member's. The root's table can't tell it from the worker's when its SNAT port is
	// the worker's, so the space's own must refuse it.
	pid := worker.PID
	refusals := func() uint64 { return countersIn(spaceTable(t, pid)) }
	if mode == supervisor.IsolationContainer {
		pid = os.Getpid() // the worker's network is the test's
		refusals = func() uint64 { return dropped(t, "space_out") }
	}
	before := refusals()
	inWorker(t, pid, func() {
		tun := openTun(t, "tp-member0")
		ip(t, "link", "set", "tp-member0", "up")
		ip(t, "route", "add", memberAddr.String()+"/32", "dev", "tp-member0")
		d := udp4Packet(memberAddr, blockedPrivate, probePort, int(learned.Port()), []byte(tagged("member")))
		ipChecksum(d[:20])
		for range 5 {
			_, _ = tun.Write(d)
		}
	})
	supervisor.PollKernel(t, 15*time.Second, "the member's packets refused", func() error {
		if n := refusals(); n < before+5 {
			return fmt.Errorf("%d, from %d", n, before)
		}
		return nil
	})

	var asks []string
	for _, a := range refused {
		asks = append(asks, "direct="+a)
	}
	chain := map[supervisor.Isolation]string{supervisor.IsolationSupervisor: "space_out", supervisor.IsolationContainer: "worker_out"}[mode]
	before = dropped(t, chain)
	configure(append(asks, sends...)...)
	for _, a := range refused {
		awaitLine(fmt.Sprintf("direct %s granted=false", a))
	}
	count := at.count(tagged("direct"))
	awaitDrops(t, chain, before, 20)
	if n := at.count(tagged("direct")); n != count {
		t.Errorf("%d packets left for the address after it was given back", n-count)
	}
	if n := at.count(tagged("member")); n > 0 {
		t.Errorf("%d of a member's packets left by the grant", n)
	}

	arrive := func(a *arrivals, what, tag string, n int) {
		t.Helper()
		before := a.count(tagged(tag))
		supervisor.Await(t, 10*time.Second, what, func() error {
			if got := a.count(tagged(tag)) - before; got < n {
				return fmt.Errorf("%d so far", got)
			}
			return nil
		})
	}
	// What a later map has a link dial by the exit interface goes by that alone, and
	// isn't granted again, nor what is asked for with it.
	public := netip.AddrPortFrom(internet4, probePort+1)
	granted := []string{"direct=" + public.String(), public.String() + "#public"}
	configure(granted...)
	arrive(at, "the worker at a public address", "public", 1)
	space.Dials = []supervisor.Dial{{Address: public, Network: "udp", ByExitInterface: true}}
	configure(granted...)
	arrive(exit, "the dial by the interface", "public", 1)
	count = at.count(tagged("public"))
	arrive(exit, "the dial by the interface", "public", 5)
	if n := at.count(tagged("public")); n != count {
		t.Errorf("%d packets to a dial by the interface left by the uplink", n-count)
	}
	configure(fmt.Sprintf("direct=%v,%v", learned, public))
	awaitLine(fmt.Sprintf("direct %v,%v granted=false", learned, public))
	space.Dials = nil

	// Without the uplink's route the rest of the routing has the exit interface's; a
	// container's worker gets none.
	if mode == supervisor.IsolationSupervisor {
		defaultByUplink(t)
		configure(granted...)
		arrive(at, "the worker at a public address", "public", 1)
		count, before = exit.count(tagged("public")), dropped(t, chain)
		ip(t, "-4", "route", "flush", "default")
		awaitDrops(t, chain, before, 5)
		if n := exit.count(tagged("public")); n != count {
			t.Errorf("%d packets to a learned address left by the exit interface", n-count)
		}
	}

	configure("direct=" + learned.String())
	holds := func() bool { return strings.Contains(nftTable(t)+exitRouting(t), learned.Addr().String()) }
	supervisor.PollKernel(t, 10*time.Second, "the grant", func() error {
		if !holds() {
			return errors.New("not there")
		}
		return nil
	})
	if err := unix.Kill(worker.PID, unix.SIGKILL); err != nil {
		t.Fatal(err)
	}
	supervisor.PollKernel(t, 10*time.Second, "the dead worker's grant to go", func() error {
		if holds() {
			return errors.New("still there")
		}
		return nil
	})
}
