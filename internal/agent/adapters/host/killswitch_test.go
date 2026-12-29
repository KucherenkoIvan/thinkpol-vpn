package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// What may leave gets the OS's own beside it: the links' mark and, with the tunnel, what
// the route table sends around it.
func TestTheRulesSayWhatMayLeave(t *testing.T) {
	ctx := t.Context()
	n := NewNetwork(NetworkOptions{Device: &Device{}, Log: slog.New(slog.DiscardHandler)})
	n.tun = "thinkpol0"
	k := NewKillSwitch(n.o.Device, n, n.o.Log)
	entry, noDNS, direct := mustSet(t, "203.0.113.50/32"), mustSet(t, "192.168.1.1/32"), mustSet(t, "198.51.100.0/24", "2001:db8:d0::/48")
	starting := func(when string, l domain.MayLeave) {
		t.Helper()
		if r := k.rules(l); r.TUN != "" || r.Mark != routetable.Mark || !r.Allow.Equal(entry) || !r.NoDNS.Equal(noDNS) || r.Direct != nil || r.Upstreams != nil || r.Learned != nil {
			t.Errorf("%s: %+v", when, r)
		}
	}
	starting("no route table", domain.MayLeave{Tunnel: true, Allow: entry, NoDNS: noDNS})
	n.routes = newRouteTable(&wantsTable{}, domain.ModeTunnel, nil, func() {})
	upstream, way := netip.MustParseAddrPort("192.0.2.53:53"), learned.Way{From: 40001, To: netip.MustParseAddrPort("192.0.2.77:50123")}
	if err := errors.Join(n.routes.Enforce(ctx, dataplane.RouteTableWant{TUN: n.tun, Direct: direct}), n.routes.SetDirectUpstreams(ctx, []netip.AddrPort{upstream})); err != nil {
		t.Fatal(err)
	}
	n.Learn(ctx, []learned.Way{way})
	starting("no tunnel", domain.MayLeave{Allow: entry, NoDNS: noDNS})
	r := k.rules(domain.MayLeave{Tunnel: true, Allow: entry})
	if r.TUN != n.tun || r.Mark != routetable.Mark || !r.Allow.Equal(entry) || !r.Direct.Equal(direct) || !slices.Equal(r.Upstreams, []netip.AddrPort{upstream}) ||
		!slices.Equal(r.Learned, []firewall.LearnedWay{firewall.LearnedWay(way)}) {
		t.Errorf("with the tunnel: %+v", r)
	}
}

// onFirewall is a kill switch on fw; every 0 is the default period.
func onFirewall(fw Firewall, every time.Duration, log io.Writer) *KillSwitch {
	dev := &Device{NewKillSwitch: func() Firewall { return fw }, KillSwitchReapply: every}
	return NewKillSwitch(dev, &Network{}, slog.New(slog.NewTextHandler(log, nil)))
}

// skippedKillSwitch counts its Applies; while skip names an interface
// each one leaves the rules in place and fails as the macOS kill switch
// does on a pf skip, and while fail is set each fails leaving what was.
type skippedKillSwitch struct {
	applies, closes int
	skip            string
	fail            error
}

func (s *skippedKillSwitch) Apply(context.Context, firewall.KillSwitchRules) error {
	s.applies++
	switch {
	case s.fail != nil:
		return s.fail
	case s.skip != "":
		return fmt.Errorf("%w: firewall: pf skips %s (`set skip on`), so the kill switch never sees its packets", firewall.ErrKillSwitchOverridden, s.skip)
	}
	return nil
}

func (s *skippedKillSwitch) Close() error { s.closes++; return nil }

// A pf skip (the rules in place, passed around) is applied again at the
// re-apply tick, not at every event in between: each Apply costs pfctl
// runs, and the skip is someone else's setting. It stays
// failed in between and the warning is logged once; the tick after
// the skip went finds it gone; other rules asked are applied at once.
// Any other failure, one that left the rules in place included (a
// read-back and the state kill that failed), is retried at every event,
// as before. A due call (the stop's, a toggle's) applies at once, and so
// does an on after an off.
func TestAKillSwitchInPlaceButFailingIsRetriedAtTheTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const every = killSwitchReapply
		ks, start := &skippedKillSwitch{skip: "en0"}, time.Now()
		var log strings.Builder
		k := onFirewall(ks, 0, &log)
		r, r2 := domain.MayLeave{Allow: mustSet(t, "203.0.113.50/32")}, domain.MayLeave{Allow: mustSet(t, "203.0.113.51/32")}
		stepDue := func(at time.Duration, l domain.MayLeave, applies int, enforced, due bool) {
			t.Helper()
			bubble.Pass(at - time.Since(start))
			err := k.Hold(t.Context(), l, due)
			if ks.applies != applies || (err == nil) != enforced {
				t.Fatalf("at %v: %d applies, want %d; enforced %v (%v), want %v", at, ks.applies, applies, err == nil, err, enforced)
			}
		}
		step := func(at time.Duration, l domain.MayLeave, applies int, enforced bool) {
			t.Helper()
			stepDue(at, l, applies, enforced, false)
		}
		step(50*time.Millisecond, r, 1, false)
		step(every/4, r, 1, false) // events between ticks
		step(every/2-time.Millisecond, r, 1, false)
		step(every+time.Millisecond, r, 2, false) // the tick
		step(every+every/4, r, 2, false)
		if n := strings.Count(log.String(), "pf skips en0"); n != 1 {
			t.Errorf("the skip warned %d times, want once:\n%s", n, log.String())
		}
		step(every+every/3, r2, 3, false) // other rules: at once
		ks.skip = ""
		step(every+every/2, r2, 3, false)           // gone, not yet seen
		step(2*every+time.Millisecond, r2, 4, true) // seen at the tick
		ks.fail = errors.New("pfctl: the load failed")
		step(3*every, r2, 5, false)
		step(3*every+every/4, r2, 6, false) // retried at every event
		step(3*every+every/3, r2, 7, false)
		ks.fail = fmt.Errorf("%w: firewall: list the kill switch's table: pfctl failed; DIOCBUSY: the device is busy", firewall.ErrKillSwitchInPlace)
		step(4*every, r2, 8, false)
		step(4*every+every/4, r2, 9, false) // in place, no skip: at every event too

		ks.fail, ks.skip = nil, "en0"
		step(5*every, r2, 10, false)
		step(5*every+every/8, r2, 10, false)          // held
		stepDue(5*every+every/4, r2, 11, false, true) // the stop's or a toggle's
		bubble.Pass(every / 12)
		if err := k.Remove(); err != nil {
			t.Fatalf("off: %v", err)
		}
		step(5*every+every/2, r2, 12, false) // on again, the same rules, within the hold
	})
}

// A kill switch removed stays removed without another Close at every stop and toggle
// while off: the macOS Close runs pfctl under context.Background, and a hung one would
// hold the stop.
func TestARemovedKillSwitchIsClosedOnce(t *testing.T) {
	ks := &skippedKillSwitch{}
	k, l := onFirewall(ks, 0, io.Discard), domain.MayLeave{Allow: mustSet(t, "203.0.113.50/32")}
	remove := func(closes int) {
		t.Helper()
		if err := k.Remove(); err != nil || ks.closes != closes {
			t.Fatalf("%d Closes, want %d (%v)", ks.closes, closes, err)
		}
	}
	for closes := range 2 {
		if err := k.Hold(t.Context(), l, true); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			remove(closes + 1)
		}
	}
	if ks.applies != 2 {
		t.Fatalf("%d applies, want 2", ks.applies)
	}
}

// countingKillSwitch counts its Applies, keeps the direct timeout set
// and the one set when it was first applied, and fails each Close with
// closeErr.
type countingKillSwitch struct {
	applies      int
	direct       time.Duration
	firstApplied time.Duration
	closeErr     error
}

func (c *countingKillSwitch) SetDirectTimeout(d time.Duration) { c.direct = d }

func (c *countingKillSwitch) Apply(context.Context, firewall.KillSwitchRules) error {
	if c.applies == 0 {
		c.firstApplied = c.direct
	}
	c.applies++
	return nil
}

func (c *countingKillSwitch) Close() error { return c.closeErr }

// The kill switch in place is applied again at every re-apply tick, the
// tick handled a little after it fired included: on Linux that renews the
// direct destinations well within firewall.DirectTimeout. The period is
// killSwitchReapply unless the host sets one (the lab's shorter one).
func TestTheKillSwitchIsReappliedAtEveryTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for set, every := range map[time.Duration]time.Duration{0: killSwitchReapply, 2 * time.Second: 2 * time.Second, time.Hour: killSwitchReapply} {
			ks := &countingKillSwitch{}
			k, l := onFirewall(ks, set, io.Discard), domain.MayLeave{Allow: mustSet(t, "203.0.113.50/32")}
			if d := k.dev.ReapplyEvery(); d != every {
				t.Errorf("the period set to %v: %v, want %v", set, d, every)
			}
			tick := time.Now()
			for i := range 6 {
				// The node loop handles a tick late, by more or less each time.
				for what, at := range []time.Duration{time.Duration(50-49*(i%2)) * time.Millisecond, every / 4} {
					bubble.Pass(time.Until(tick.Add(at)))
					if err := k.Hold(t.Context(), l, false); err != nil || ks.applies != i+1 {
						t.Fatalf("every %v, tick %d, event %d: %d applies, want %d (%v)", every, i, what, ks.applies, i+1, err)
					}
				}
				tick = tick.Add(every)
			}
		}
	})
	if firewall.DirectTimeout < 2*killSwitchReapply {
		t.Errorf("firewall.DirectTimeout %v leaves no stall margin over a %v re-apply", firewall.DirectTimeout, killSwitchReapply)
	}
}

// The direct timeout is three re-apply periods: 30 s, firewall.DirectTimeout, unless a lab
// host shortened the period. A removal that fails keeps the kill switch it made to remove a
// previous run's; the next Hold applies that one, timeout and all.
func TestTheKillSwitchDirectTimeoutIsThreePeriods(t *testing.T) {
	for set, want := range map[time.Duration]time.Duration{0: 30 * time.Second, 2 * time.Second: 6 * time.Second, time.Hour: 30 * time.Second} {
		for _, closeErr := range []error{nil, errors.New("nft: busy")} {
			ks := &countingKillSwitch{closeErr: closeErr}
			k := onFirewall(ks, set, io.Discard)
			if closeErr != nil && k.Remove() == nil {
				t.Fatal("removed")
			}
			if err := k.Hold(t.Context(), domain.MayLeave{Allow: mustSet(t, "203.0.113.50/32")}, false); err != nil {
				t.Fatal(err)
			}
			if ks.applies != 1 || ks.firstApplied != want {
				t.Errorf("the period set to %v: %d applies, direct timeout %v at the first, want %v", set, ks.applies, ks.firstApplied, want)
			}
		}
	}
	if firewall.DirectTimeout != 30*time.Second {
		t.Errorf("firewall.DirectTimeout is %v, the design's 30 s", firewall.DirectTimeout)
	}
}

// scriptedKillSwitch answers each Apply with the next of errs (nil once
// they run out), putting the rules in place unless the error says
// nothing changed, and each Close with closeErr.
type scriptedKillSwitch struct {
	in       *firewall.KillSwitchRules
	errs     []error
	closeErr error
}

func (s *scriptedKillSwitch) Apply(_ context.Context, r firewall.KillSwitchRules) error {
	var err error
	if len(s.errs) > 0 {
		err, s.errs = s.errs[0], s.errs[1:]
	}
	if err == nil || errors.Is(err, firewall.ErrKillSwitchInPlace) {
		s.in = &r
	}
	return err
}

func (s *scriptedKillSwitch) Close() error {
	if s.closeErr == nil {
		s.in = nil
	}
	return s.closeErr
}

// The stop warns whenever rules are InPlace, an Apply that put them there but failed
// (bridges unlisted on Linux, a read-back that failed on macOS) included; not when nothing
// was ever put in place or a Close removed it.
func TestARuleSetLeftBehindIsInPlace(t *testing.T) {
	inPlace := fmt.Errorf("%w: the bridges can't be listed", firewall.ErrKillSwitchInPlace)
	refused := errors.New("the load failed")
	for _, c := range []struct {
		name  string
		ks    *scriptedKillSwitch
		holds []bool // else it's removed
		want  bool
	}{
		{"in place with an error", &scriptedKillSwitch{errs: []error{inPlace}}, []bool{true}, true},
		{"in place with an error, then again", &scriptedKillSwitch{errs: []error{inPlace, inPlace}}, []bool{true, true}, true},
		{"applied, then a failure that left it", &scriptedKillSwitch{errs: []error{nil, refused}}, []bool{true, true}, true},
		{"never in place", &scriptedKillSwitch{errs: []error{refused}}, []bool{true}, false},
		{"in place with an error, then removed", &scriptedKillSwitch{errs: []error{inPlace}}, []bool{true, false}, false},
		{"in place, the removal failed", &scriptedKillSwitch{errs: []error{inPlace}, closeErr: refused}, []bool{true, false}, true},
	} {
		k := onFirewall(c.ks, 0, io.Discard)
		for _, holds := range c.holds {
			if failing := c.ks.closeErr != nil || len(c.ks.errs) > 0 && c.ks.errs[0] != nil; holds {
				if err := k.Hold(t.Context(), domain.MayLeave{Allow: mustSet(t, "203.0.113.50/32")}, true); (err != nil) != failing {
					t.Errorf("%s: %v", c.name, err)
				}
			} else if err := k.Remove(); (err != nil) != failing {
				t.Errorf("%s: %v", c.name, err)
			}
		}
		if (c.ks.in != nil) != c.want {
			t.Fatalf("%s: the script left %v in place: the case proves nothing", c.name, c.ks.in)
		}
		if got := k.InPlace(); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
