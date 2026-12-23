package dns

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Causes reads every named cause of a joined, wrapped problem, once
// each and in order; an unprotected problem that names none gets
// CauseUnnamed; one that isn't unprotected has none.
func TestCausesReadsEveryNamedCause(t *testing.T) {
	stale := fmt.Errorf("%w: read failed", ErrUpstreamsStale)
	byHand := unprotectedf("DNS set by hand on %q", "Wi-Fi")
	cases := []struct {
		name    string
		problem error
		want    []string
	}{
		{"none", nil, nil},
		{"stale only", stale, nil},
		{"no system upstream", fmt.Errorf("%w: none", ErrNoSystemUpstream), nil},
		{"one", byHand, []string{`DNS set by hand on "Wi-Fi"`}},
		{"joined beside stale", errors.Join(byHand, stale, unprotectedf("another resolver takes every name (/etc/resolver)")),
			[]string{`DNS set by hand on "Wi-Fi"`, "another resolver takes every name (/etc/resolver)"}},
		{"wrapped and repeated", fmt.Errorf("%w: %w", ErrUnprotected, errors.Join(byHand, fmt.Errorf("again: %w", byHand))),
			[]string{`DNS set by hand on "Wi-Fi"`}},
		{"unnamed", fmt.Errorf("%w: something", ErrUnprotected), []string{CauseUnnamed}},
		{"unnamed beside named", errors.Join(byHand, fmt.Errorf("dns: keeping the configuration: %w", errors.New("disk full")), stale),
			[]string{`DNS set by hand on "Wi-Fi"`, CauseUnnamed}},
		{"behind a prefix", fmt.Errorf("%w: %w", errors.New("agent: connected, but"), byHand), []string{`DNS set by hand on "Wi-Fi"`}},
		{"untagged", errors.New("an adapter's own failure"), []string{CauseUnnamed}},
	}
	for _, c := range cases {
		if got := Causes(c.problem); !slices.Equal(got, c.want) {
			t.Errorf("%s: causes %q, want %q", c.name, got, c.want)
		}
	}
}

// Pointing the OS at the node failing names its own cause, unless the
// failure names causes of its own, which stay the causes.
func TestPointingFailedKeepsTheCausesItWraps(t *testing.T) {
	plain := PointingFailed(errors.New("SetLinkDNS: access denied"))
	if !Unprotected(plain) || !slices.Equal(Causes(plain), []string{"pointing the system's DNS at the node failed"}) {
		t.Errorf("plain failure: %v, causes %q", plain, Causes(plain))
	}
	named := PointingFailed(errors.Join(unprotected("no active network service to point at the node", nil)))
	if !Unprotected(named) || !slices.Equal(Causes(named), []string{"no active network service to point at the node"}) {
		t.Errorf("named failure: %v, causes %q", named, Causes(named))
	}
}

// A failed Update beside the OS configuration's own Problem names every
// cause as PointingFailed and the Problem would, and says the failure
// once when the Problem holds it already.
func TestPointingFailedBesideSaysTheFailureOnce(t *testing.T) {
	byHand := unprotectedf("DNS set by hand on %q", "Wi-Fi")
	stale := fmt.Errorf("%w: the last read failed", ErrUpstreamsStale)
	named := unprotected("overriding the DNS on a network service failed", errors.New("scutil: store full"))
	plain := errors.New("scutil: no answer")
	pointing := "pointing the system's DNS at the node failed"
	for _, c := range []struct {
		name         string
		err, problem error
		want         []string
	}{
		{"named, held", named, errors.Join(named, byHand, stale), []string{"overriding the DNS on a network service failed", `DNS set by hand on "Wi-Fi"`}},
		{"plain, held", plain, errors.Join(fmt.Errorf("%w: %w", ErrUnprotected, plain), byHand), []string{pointing, CauseUnnamed, `DNS set by hand on "Wi-Fi"`}},
		{"named, apart", named, errors.Join(byHand, stale), []string{"overriding the DNS on a network service failed", `DNS set by hand on "Wi-Fi"`}},
		{"plain, apart", plain, stale, []string{pointing}},
		{"no problem", plain, nil, []string{pointing}},
	} {
		p := PointingFailedBeside(c.err, c.problem)
		if got := Causes(p); !slices.Equal(got, c.want) {
			t.Errorf("%s: causes %q, want %q", c.name, got, c.want)
		}
		if n := strings.Count(p.Error(), c.err.Error()); n != 1 {
			t.Errorf("%s: the failure told %d times: %v", c.name, n, p)
		}
		if c.problem != nil && errors.Is(c.problem, ErrUpstreamsStale) && !errors.Is(p, ErrUpstreamsStale) {
			t.Errorf("%s: stale upstreams lost: %v", c.name, p)
		}
	}
}

func TestDomainListCutsALongList(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{"a.example"}, "a.example"},
		{[]string{"a.example", "b.example", "c.example"}, "a.example, b.example, c.example"},
		{[]string{"a.example", "b.example", "c.example", "d.example"}, "a.example, b.example, c.example and 1 more"},
		{[]string{strings.Repeat("a", 63) + "é.example"}, strings.Repeat("a", 63) + "…"},
		{[]string{strings.Repeat("b", 64), strings.Repeat("c", 70)}, strings.Repeat("b", 64) + ", " + strings.Repeat("c", 64) + "…"},
	} {
		if got := domainList(c.in); got != c.want {
			t.Errorf("domainList(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// NotUnprotected keeps what a problem says of the direct upstreams and
// drops every unprotected part, an untagged one too.
func TestNotUnprotectedKeepsTheUpstreamsParts(t *testing.T) {
	stale := fmt.Errorf("%w: reading the primary service's DNS servers failed", ErrUpstreamsStale)
	other := unprotectedf("another resolver takes every name (%s)", "a network service")
	for _, c := range []struct {
		name    string
		problem error
		want    []error
	}{
		{"nil", nil, nil},
		{"unprotected", other, nil},
		{"untagged", errors.New("the store is unreadable"), nil},
		{"stale", stale, []error{stale}},
		{"both", errors.Join(other, stale, ErrNoSystemUpstream), []error{stale, ErrNoSystemUpstream}},
	} {
		got := NotUnprotected(c.problem)
		if len(c.want) == 0 {
			if got != nil {
				t.Errorf("%s: %v, want nil", c.name, got)
			}
			continue
		}
		if Unprotected(got) {
			t.Errorf("%s: %v is unprotected", c.name, got)
		}
		for _, w := range c.want {
			if !errors.Is(got, w) {
				t.Errorf("%s: %v lacks %v", c.name, got, w)
			}
		}
	}
}
