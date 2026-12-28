package firewall

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// hookUser is the guard or the kill switch: both hang under the one hook.
type hookUser struct {
	name, anchor string
	// apply starts one on r; restored says its error is the one a restored
	// hook gives.
	start    func(r *rig, t *testing.T) (apply func() error)
	restored func(error) bool
}

var hookUsers = []hookUser{
	{"the guard", GuardAnchor, func(r *rig, t *testing.T) func() error {
		g, e := r.guard(), exempt(t)
		return func() error { return g.Apply(context.Background(), e) }
	}, func(err error) bool {
		return errors.Is(err, errNoHook) && !errors.Is(err, routetable.ErrGuardUnsupported)
	}},
	{"the kill switch", KillSwitchAnchor, func(r *rig, t *testing.T) func() error {
		k, rules := r.killSwitch(), upRules(t)
		return func() error { return k.Apply(context.Background(), rules) }
	}, func(err error) bool { return errors.Is(err, errNoHook) && errors.Is(err, ErrKillSwitchOverridden) }},
}

// The main ruleset flushed, or replaced without Apple's hook, gets the hook
// back at the next Apply, after the other owner's rules, which stay; the
// states pf passed meanwhile are killed. That Apply fails, so the status tells
// of the gap; the one after is whole and inserts nothing.
func TestTheHookIsPutBack(t *testing.T) {
	for _, u := range hookUsers {
		for _, main := range [][]string{
			nil,
			stockMain[:1],
			{`scrub-anchor "com.apple/*" all fragment reassemble`, `block drop in all`, `anchor "other/*" all`},
		} {
			r := newRig(t)
			apply := u.start(r, t)
			if err := apply(); err != nil {
				t.Fatal(err)
			}
			passed := fakeState{"tcp", netip.AddrPortFrom(ownV6, 50000), netip.MustParseAddrPort("[2001:db8:ab::7]:443"), true}
			r.pf.set(func(f *fakePF) { f.main, f.states = main, []fakeState{passed} })
			if err := apply(); !u.restored(err) {
				t.Errorf("%s, main ruleset %q: %v, want a failure that says the hook was missing", u.name, main, err)
			}
			if want := append(slices.Clone(main), stockMain[1]); !slices.Equal(r.pf.main, want) {
				t.Errorf("%s: main ruleset %q, want %q", u.name, r.pf.main, want)
			}
			if left := r.pf.stateList(); len(left) != 0 {
				t.Errorf("%s: states made while pf ran no hook survived: %v", u.name, left)
			}
			if len(r.pf.anchor(u.anchor).rules) == 0 || !r.pf.isOn() {
				t.Errorf("%s isn't in place under the restored hook, pf on %v", u.name, r.pf.isOn())
			}
			if err := apply(); err != nil || r.pf.ran("insertHook") != 1 {
				t.Errorf("%s: the next Apply %v, %d inserts in all, want none and 1", u.name, err, r.pf.ran("insertHook"))
			}
			r.pf.set(func(f *fakePF) { f.main = main })
			if err := apply(); !u.restored(err) || r.pf.ran("insertHook") != 2 {
				t.Errorf("%s, flushed again: %v, %d inserts in all, want the failure again and 2", u.name, err, r.pf.ran("insertHook"))
			}
		}
	}
}

// The guard and the kill switch each enforced nothing while the hook was gone,
// so the one that finds it put back by the other fails too, with the states pf
// passed meanwhile killed: the guard's own kill takes no IPv4 state.
func TestEachTellsOfTheHookTheOtherPutBack(t *testing.T) {
	for i, first := range hookUsers {
		then := hookUsers[1-i]
		r := newRig(t)
		applyFirst, applyThen := first.start(r, t), then.start(r, t)
		if err := errors.Join(applyFirst(), applyThen()); err != nil {
			t.Fatal(err)
		}
		r.pf.set(func(f *fakePF) {
			f.main = nil
			f.states = []fakeState{
				{"tcp", netip.AddrPortFrom(ownV6, 50000), netip.MustParseAddrPort("[2001:db8:ab::7]:443"), true},
				{"tcp", netip.AddrPortFrom(ownV4, 50000), netip.MustParseAddrPort("203.0.113.7:443"), true},
			}
		})
		if err := applyFirst(); !first.restored(err) {
			t.Errorf("%s: %v", first.name, err)
		}
		if err := applyThen(); !then.restored(err) || r.pf.ran("insertHook") != 1 {
			t.Errorf("%s after %s: %v, %d inserts, want a failure that says the hook was missing, and 1", then.name, first.name, err, r.pf.ran("insertHook"))
		}
		if left := r.pf.stateList(); len(left) != 0 {
			t.Errorf("%s first: states made while pf ran no hook survived: %v", first.name, left)
		}
		if err := errors.Join(applyFirst(), applyThen()); err != nil {
			t.Errorf("%s first: the next Applies: %v", first.name, err)
		}
	}
}

// The guard's poll applies it again when the kill switch put the hook back.
func TestTheGuardsPollSeesTheHookTheKillSwitchPutBack(t *testing.T) {
	r := newRig(t)
	g, k := r.guard(), r.killSwitch()
	if err := errors.Join(g.Apply(context.Background(), exempt(t)), k.Apply(context.Background(), upRules(t))); err != nil {
		t.Fatal(err)
	}
	r.pf.set(func(f *fakePF) { f.main = nil })
	if err := k.Apply(context.Background(), upRules(t)); !errors.Is(err, errNoHook) {
		t.Fatal(err)
	}
	if !g.broken(context.Background()) {
		t.Error("the guard's poll finds nothing to do")
	}
}

// Another program's `pass quick` ahead of the hook takes packets past the kill
// switch, so Apply says so for as long as it is there; the states it made are
// killed once it is gone.
func TestKillSwitchTellsOfAPassAheadOfTheHook(t *testing.T) {
	for rule, told := range map[string]bool{
		"pass out quick all flags S/SA keep state":              true,
		"pass quick inet proto tcp from any to any":             true,
		"pass out log quick on en0 inet all no state":           true,
		"pass out quick on ! lo0 all":                           true,
		"pass in quick all":                                     false,
		"pass out all":                                          false,
		"block drop out quick inet proto udp all":               false,
		"pass quick on lo0 all flags S/SA keep state":           false,
		"pass out quick on utun7 all no state":                  false,
		`pass out quick inet all label "on lo0" flags S/SA`:     true,
		`pass out quick on utun70 inet all flags S/SA no state`: true,
	} {
		r := newRig(t)
		k := r.killSwitch()
		apply := func() error { return k.Apply(context.Background(), upRules(t)) }
		if err := apply(); err != nil {
			t.Fatal(err)
		}
		r.pf.set(func(f *fakePF) { f.main = []string{rule} })
		if err := apply(); !errors.Is(err, errNoHook) {
			t.Errorf("%s: %v, want a failure that says the hook was missing", rule, err)
		}
		if err := apply(); (err != nil) != told || told && !errors.Is(err, ErrKillSwitchOverridden) {
			t.Errorf("%s, then the hook: %v, want a failure: %v", rule, err, told)
		}
		if !told {
			continue
		}
		r.pf.set(func(f *fakePF) {
			f.main = stockMain
			f.states = []fakeState{{"tcp", netip.AddrPortFrom(ownV4, 50000), netip.MustParseAddrPort("203.0.113.7:443"), true}}
		})
		if err := apply(); err != nil {
			t.Errorf("%s, gone: %v", rule, err)
		}
		if left := r.pf.stateList(); len(left) != 0 {
			t.Errorf("%s, gone: its states survived: %v", rule, left)
		}
	}
}

// A line that calls com.apple/* but isn't a hook the guard can use, or is one
// it can't read, gets no other beside it: with the latter every Apply would
// add one.
func TestNoSecondHookBesideOneThatCantBeRead(t *testing.T) {
	for _, u := range hookUsers {
		for _, line := range []string{`anchor "com.apple/*" in all`, `anchor "/com.apple/*" all rtable 0`} {
			r := newRig(t)
			r.pf.main = []string{line}
			if err := u.start(r, t)(); err == nil || r.pf.ran("insertHook") != 0 || r.pf.isOn() {
				t.Errorf("%s, %s: %v, %d inserts, pf on %v", u.name, line, err, r.pf.ran("insertHook"), r.pf.isOn())
			}
		}
	}
}

// The request as this struct of XNU's gives it, computed from its header in C:
// a size or an offset off, and the kernel would refuse it or read another
// anchor.
func TestInsertRuleIsLaidOutAsXNUHasIt(t *testing.T) {
	if off := unsafe.Offsetof(pfiocRule{}.anchorCall); off != 1040 || diocInsertRule != 0xcc20441b {
		t.Errorf("anchor_call at %d, request %#x, want 1040 and 0xcc20441b", off, diocInsertRule)
	}
}

// An anchor nothing evaluates guards nothing: without the main ruleset's
// hook, and with the kernel refusing to take it back, the guard fails as any retried failure does, never
// unsupported, and loads and enables nothing; it is whole once the hook is
// there, however late.
func TestWithoutTheAppleHookTheGuardWaitsForIt(t *testing.T) {
	for _, main := range [][]string{
		nil, // not loaded yet, or the main ruleset flushed
		{`scrub-anchor "com.apple/*" all fragment reassemble`},
		{`anchor "com.apple/*" in all`},
		{`pass out all`, `anchor "other/*" all`},
	} {
		r := newRig(t)
		r.pf.main, r.pf.noInsert = main, true
		g := r.guard()
		e := exempt(t)
		for range 3 { // retried, and still failing as an ordinary failure
			err := g.Apply(context.Background(), e)
			if err == nil || errors.Is(err, routetable.ErrGuardUnsupported) {
				t.Fatalf("%q: %v, want an ordinary failure", main, err)
			}
		}
		if n := r.pf.ran("-f") + r.pf.ran("-E"); n != 0 || r.pf.isOn() {
			t.Fatalf("%q: loaded or enabled %d times, pf on %v", main, n, r.pf.isOn())
		}
		r.pf.set(func(f *fakePF) { f.main = stockMain })
		if err := g.Apply(context.Background(), e); err != nil {
			t.Fatalf("%q, then the hook: %v", main, err)
		}
		r.whole(t, e)
	}
}

// Through the route table: the routes go in at once, the guard reads as
// failing (not unsupported, which would stop it for good) until it is applied
// again under the hook it put back.
func TestTheRouteTableTakesTheGuardUnderTheRestoredHook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.pf.main = nil
		enf := routetable.OpenWithGuard(routesOnly{}, newIPv6Guard(r.pf, r.store(), guardPoll, ownAddrs), slog.New(slog.NewTextHandler(io.Discard, nil)))
		defer func() { _ = enf.Close() }()
		w := routetable.Want{TUN: "utun7", Direct: set(t, "2001:db8:d0::/48"), Upstreams: aps("[2001:db8:53::1]:53")}
		if err := enf.Enforce(context.Background(), w); err != nil {
			t.Fatal(err)
		}
		// routesOnly shows no TUN, so the routes read as down, but they are in.
		if st := enf.Status(); st.Routes == 0 || st.GuardEnforced || st.GuardError != dataplane.RouteTableGuardFailed {
			t.Fatalf("status %+v, want the routes and %s", st, dataplane.RouteTableGuardFailed)
		}
		bubble.Pass(guardPoll + time.Second)
		if st := enf.Status(); !st.GuardEnforced || st.GuardError != "" || !r.pf.isOn() {
			t.Errorf("a poll later: %+v, pf on %v", st, r.pf.isOn())
		}
	})
}
