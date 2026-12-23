//go:build darwin || windows || (linux && !android)

package dns

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
)

// fakeHost keeps one rule, as the registry does.
type fakeHost struct {
	mu      sync.Mutex
	own     nameRule
	policy  bool
	ups     []winAdapter
	readErr error
	setErr  error
	changed chan struct{}
}

func (h *fakeHost) do(f func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f()
}

func (h *fakeHost) rule() (r nameRule, err error) { h.do(func() { r = h.own }); return }

func (h *fakeHost) writeRule(r nameRule) (err error) {
	h.do(func() {
		h.own.names = r.names // a write that fails half way leaves this much
		if err = h.setErr; err == nil {
			h.own = r
		}
	})
	return
}
func (h *fakeHost) removeRule() error { h.do(func() { h.own = nameRule{} }); return nil }

func (h *fakeHost) policyRules() (is bool, err error) { h.do(func() { is = h.policy }); return }

func (h *fakeHost) adapters() (a []winAdapter, err error) {
	h.do(func() { a, err = h.ups, h.readErr })
	return
}

func (h *fakeHost) watch(context.Context) (<-chan struct{}, error) { return h.changed, nil }

func (h *fakeHost) has(names ...string) bool { r, _ := h.rule(); return slices.Equal(r.names, names) }

var (
	v4, v6 = netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::1")
	router = netip.MustParseAddr("192.0.2.254")
	office = netip.MustParseAddr("192.0.2.53")
)

func spaceNames() SystemConfig {
	return SystemConfig{Interface: "tun", Servers: []netip.Addr{v4, v6}, Search: []string{"home.internal"}, Supplemental: true}
}

func uplink(servers ...netip.Addr) []winAdapter {
	return []winAdapter{{servers: servers, hasDefault: true}}
}

func TestANameRuleTakesTheSpacesNamesAlone(t *testing.T) {
	want := nameRule{version: 1, names: []string{".home.internal"}, servers: "192.0.2.1;2001:db8::1", options: 8}
	if got := nameRuleFor(spaceNames()); !got.equal(want) {
		t.Errorf("the rule: %+v, want %+v", got, want)
	}
	nameless, nowhere := spaceNames(), spaceNames()
	nameless.Search, nowhere.Servers = nil, nil
	for _, c := range []SystemConfig{nameless, nowhere} {
		h := &fakeHost{}
		if s, err := setWindowsDNS(h, c); err == nil || s != nil || h.own.names != nil {
			t.Errorf("%+v: err %v, rule %+v, want a refusal that writes nothing", c, err, h.own)
		}
	}
}

// In mode tunnel the rule is for every name, the space's name or none, and
// whatever keeps it from holding is unprotected.
func TestANameRuleTakesEveryName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &fakeHost{}
		c := SystemConfig{Interface: "tun", Servers: []netip.Addr{v4}}
		s, err := setWindowsDNS(h, c)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Restore() }()
		c.Search, c.Routed = []string{"home.internal"}, []string{"home.example.net"}
		if err := s.Update(c); err != nil || !h.has(".") || s.Problem() != nil {
			t.Errorf("Update: %v, rule %+v, problem %v", err, h.own, s.Problem())
		}
		seen := map[string]bool{} // each names its own cause
		for what, broken := range map[string]func(on bool){
			"Group Policy's table": func(on bool) { h.policy = on },
			"a rule that can't be written": func(on bool) {
				h.own, h.setErr = nameRule{}, nil
				if on {
					h.setErr = errors.New("refused")
				}
			},
		} {
			h.do(func() { broken(true) })
			bubble.Sleep(windowsCheckEvery + time.Second)
			if p := s.Problem(); !errors.Is(p, ErrUnprotected) || len(Causes(p)) != 1 || Causes(p)[0] == CauseUnnamed || seen[Causes(p)[0]] {
				t.Errorf("%s: problem %v, causes %v, want one of its own", what, p, Causes(p))
			} else {
				seen[Causes(p)[0]] = true
			}
			h.do(func() { broken(false) })
			bubble.Sleep(windowsCheckEvery + time.Second)
			if p := s.Problem(); p != nil {
				t.Errorf("%s is over, still: %v", what, p)
			}
		}
	})
}

func TestUpstreamsAreTheUplinksInWindowsOrder(t *testing.T) {
	got := adapterUpstreams([]winAdapter{
		{servers: []netip.Addr{netip.MustParseAddr("198.51.100.1")}}, // another VPN's, for its own names
		{servers: []netip.Addr{router, v4}, hasDefault: true, metric: 50},
		{servers: []netip.Addr{netip.MustParseAddr("fec0:0:0:ffff::1"), office, router}, hasDefault: true, metric: 5},
	}, []netip.Addr{v4})
	if want := []netip.Addr{office, router}; !slices.Equal(got, want) {
		t.Errorf("upstreams %v, want %v", got, want)
	}
}

func TestTheNameRuleComesAndGoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &fakeHost{changed: make(chan struct{}, 1), ups: uplink(router)}
		c := spaceNames()
		var told []netip.Addr
		c.Upstreams = func(a []netip.Addr) { told = a }
		s, err := setWindowsDNS(h, c)
		if err != nil {
			t.Fatal(err)
		}
		if !h.has(".home.internal") || s.Problem() != nil {
			t.Errorf("connected: rule %+v, problem %v", h.own, s.Problem())
		}

		h.do(func() { h.ups = uplink(office) })
		h.changed <- struct{}{}
		bubble.Sleep(time.Second) // far below the periodic check
		if !slices.Equal(told, []netip.Addr{office}) {
			t.Errorf("another network's resolver: told %v, want %v", told, office)
		}

		_ = h.removeRule() // another program
		bubble.Sleep(windowsCheckEvery)
		if !h.has(".home.internal") {
			t.Error("a rule taken away isn't written again")
		}

		c.Search = []string{"work.internal"}
		if err := s.Update(c); err != nil || !h.has(".work.internal") {
			t.Errorf("Update: %v, rule %+v", err, h.own)
		}
		if err := s.Restore(); err != nil || !h.has() {
			t.Errorf("Restore: %v, rule %+v", err, h.own)
		}
	})
}

func TestARuleHalfWrittenIsRemoved(t *testing.T) {
	h := &fakeHost{setErr: errors.New("refused")}
	if s, err := setWindowsDNS(h, spaceNames()); err == nil || s != nil || !h.has() {
		t.Errorf("err %v, rule %+v, want an error and no rule", err, h.own)
	}
}

// Windows ignores the space's rule while Group Policy has its own (RR83).
func TestGroupPolicysRulesAreAProblem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &fakeHost{policy: true}
		s, err := setWindowsDNS(h, spaceNames())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Restore() }()
		p := NotUnprotected(s.Problem())
		if !errors.Is(p, ErrNamesUnresolved) || Unprotected(s.Problem()) {
			t.Errorf("problem %v, want names unresolved and nothing unprotected", s.Problem())
		}
		h.do(func() { h.policy = false })
		bubble.Sleep(windowsCheckEvery + time.Second)
		if p := s.Problem(); p != nil {
			t.Errorf("the policy is gone, still: %v", p)
		}
	})
}

func TestWindowsUpstreamsThatCantBeReadAreStale(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &fakeHost{readErr: errors.New("refused")}
		c := spaceNames()
		c.UpstreamsUnknown = true
		told := 0
		c.Upstreams = func([]netip.Addr) { told++ }
		s, err := setWindowsDNS(h, c)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Restore() }()
		synctest.Wait()
		if !errors.Is(s.Problem(), ErrUpstreamsStale) || told != 0 {
			t.Errorf("problem %v, told %d times, want stale and nothing told", s.Problem(), told)
		}
		h.do(func() { h.readErr = nil }) // offline: no servers, yet an answer
		bubble.Sleep(windowsCheckEvery + time.Second)
		if s.Problem() != nil || told != 1 {
			t.Errorf("a good read: problem %v, told %d times, want none and once", s.Problem(), told)
		}
		h.do(func() { h.readErr = errors.New("refused") })
		bubble.Sleep(windowsCheckEvery)
		if !errors.Is(s.Problem(), ErrUpstreamsStale) || told != 1 {
			t.Errorf("a bad read after it: problem %v, told %d times, want stale and nothing told", s.Problem(), told)
		}
	})
}
