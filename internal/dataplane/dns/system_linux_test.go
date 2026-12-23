//go:build linux && !android

package dns

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// firstResolvedRead runs the read at setup as setResolved would, telling
// what it returned.
func firstResolvedRead(t *testing.T, r *resolved) {
	t.Helper()
	r.mu.Lock()
	tell := r.firstRead()
	r.mu.Unlock()
	if tell != nil {
		tell()
	}
}

// newTestResolved builds the configuration as setResolved does, without
// D-Bus (nil conn): the read and tell paths never touch it.
func newTestResolved(c SystemConfig, uplink bool, uplinkFile string) *resolved {
	return newResolved(nil, 0, c, uplink, uplinkFile)
}

// tickResolved runs one watch tick's read as the watcher would, telling
// what it returned.
func tickResolved(t *testing.T, r *resolved) {
	t.Helper()
	r.mu.Lock()
	tell := r.apply()
	r.mu.Unlock()
	if tell != nil {
		tell()
	}
}

// The caller's own read of the OS's resolvers failed (UpstreamsUnknown)
// and resolved is the OS's resolver: a missing uplink file is a failed
// read, stale until it appears; the first good read is told whether or
// not the servers changed, and an unchanged one after it tells nothing.
func TestResolvedAFailedFirstReadIsStaleUntilTheUplinkAppears(t *testing.T) {
	uplink := filepath.Join(t.TempDir(), "uplink.conf") // missing: the first read fails
	told := make(chan []netip.Addr, 8)
	c := testSystem
	c.Upstreams, c.UpstreamsUnknown = func(a []netip.Addr) { told <- a }, true
	r := newTestResolved(c, true, uplink)
	firstResolvedRead(t, r)
	if p := r.Problem(); !errors.Is(p, ErrUpstreamsStale) || Unprotected(p) {
		t.Errorf("problem after a failed first read: %v", p)
	}
	tickResolved(t, r)
	toldNothing(t, told)
	if p := r.Problem(); !errors.Is(p, ErrUpstreamsStale) {
		t.Errorf("problem after another failed read: %v", p)
	}
	if err := os.WriteFile(uplink, []byte("nameserver 192.0.2.53\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tickResolved(t, r)
	select {
	case got := <-told:
		if !slices.Equal(got, []netip.Addr{netip.MustParseAddr("192.0.2.53")}) {
			t.Errorf("told %v, want 192.0.2.53", got)
		}
	case <-time.After(time.Second):
		t.Fatal("never told the first good read")
	}
	if p := r.Problem(); p != nil {
		t.Errorf("problem after a good read: %v", p)
	}
	tickResolved(t, r)
	toldNothing(t, told)
	if p := r.Problem(); p != nil {
		t.Errorf("problem after an unchanged read: %v", p)
	}
}

// When the uplink file is readable at setup, its read is the first good
// one: it is told at once, with the stub and the node's own servers left
// out, and a later unchanged read tells nothing.
func TestResolvedTheFirstGoodReadAtSetupIsToldAtOnce(t *testing.T) {
	dir := t.TempDir()
	uplink := filepath.Join(dir, "uplink.conf")
	if err := os.WriteFile(uplink, []byte("nameserver 127.0.0.53\nnameserver 198.51.100.53\nnameserver 100.64.0.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	told := make(chan []netip.Addr, 8)
	c := testSystem
	c.Upstreams, c.UpstreamsUnknown = func(a []netip.Addr) { told <- a }, true
	r := newTestResolved(c, true, uplink)
	firstResolvedRead(t, r)
	select {
	case got := <-told:
		if !slices.Equal(got, []netip.Addr{netip.MustParseAddr("198.51.100.53")}) {
			t.Errorf("told %v, want 198.51.100.53", got)
		}
	case <-time.After(time.Second):
		t.Fatal("never told the read at setup")
	}
	if p := r.Problem(); p != nil {
		t.Errorf("problem after a good read: %v", p)
	}
	tickResolved(t, r)
	toldNothing(t, told)
}

// A failed read keeps the previous servers: a change read while the
// uplink file is readable is told, a later unreadable one tells nothing
// and keeps them, and its returning is told only when the servers
// changed.
func TestResolvedAFailedReadKeepsThePreviousServers(t *testing.T) {
	dir := t.TempDir()
	uplink := filepath.Join(dir, "uplink.conf")
	if err := os.WriteFile(uplink, []byte("nameserver 198.51.100.53\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	told := make(chan []netip.Addr, 8)
	c := testSystem
	c.Upstreams = func(a []netip.Addr) { told <- a }
	r := newTestResolved(c, true, uplink)
	firstResolvedRead(t, r)
	toldNothing(t, told)

	// resolved rewrote its list: told.
	if err := os.WriteFile(uplink, []byte("nameserver 198.51.100.99\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tickResolved(t, r)
	select {
	case got := <-told:
		if !slices.Equal(got, []netip.Addr{netip.MustParseAddr("198.51.100.99")}) {
			t.Errorf("told %v, want 198.51.100.99", got)
		}
	case <-time.After(time.Second):
		t.Fatal("never told the change")
	}

	// The file vanishes: the read failed, the previous ones are kept.
	if err := os.Remove(uplink); err != nil {
		t.Fatal(err)
	}
	tickResolved(t, r)
	toldNothing(t, told)

	// It is back, unchanged: told nothing.
	if err := os.WriteFile(uplink, []byte("nameserver 198.51.100.99\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tickResolved(t, r)
	toldNothing(t, told)
	if p := r.Problem(); p != nil {
		t.Errorf("problem after the file returned: %v", p)
	}
}

// An existing but empty uplink file is a failed read, not a good read
// with no upstreams: a zero-byte read cannot be told from a half-written
// file. Unlike the resolv.conf path, a later tick here compares against
// the servers last seen and tells on the next change, so the harm is the
// false "no upstreams" itself: it is told as the first good read and
// stands until the uplink file's next change.
func TestResolvedAnEmptyUplinkFileIsAFailedRead(t *testing.T) {
	uplink := filepath.Join(t.TempDir(), "uplink.conf") // missing: the first read fails
	told := make(chan []netip.Addr, 8)
	c := testSystem
	c.Upstreams, c.UpstreamsUnknown = func(a []netip.Addr) { told <- a }, true
	r := newTestResolved(c, true, uplink)
	firstResolvedRead(t, r)
	if p := r.Problem(); !errors.Is(p, ErrUpstreamsStale) {
		t.Errorf("problem after a failed first read: %v", p)
	}
	// The file is there but empty, as a file caught mid-write reads: no
	// answer yet.
	if err := os.WriteFile(uplink, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	tickResolved(t, r)
	toldNothing(t, told)
	if p := r.Problem(); !errors.Is(p, ErrUpstreamsStale) {
		t.Errorf("problem after an empty uplink file: %v", p)
	}
	// Written, the uplink file is the first good read, told.
	if err := os.WriteFile(uplink, []byte("nameserver 198.51.100.53\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tickResolved(t, r)
	select {
	case got := <-told:
		if !slices.Equal(got, []netip.Addr{netip.MustParseAddr("198.51.100.53")}) {
			t.Errorf("told %v, want 198.51.100.53", got)
		}
	case <-time.After(time.Second):
		t.Fatal("never told the first good read")
	}
	if p := r.Problem(); p != nil {
		t.Errorf("problem after a good read: %v", p)
	}
}

// systemd-resolved's domains past the overlay link are named per link,
// by its name (its index when it has none), and global apart; a domain
// without servers, and the overlay link's own, take no names from it.
func TestResolvedOtherLinksAreNamedPerLink(t *testing.T) {
	const overlay = 9
	names := map[int32]string{3: "eth1"}
	domains := []resolvedLinkDomain{
		{overlay, ".", true},
		{3, "example.net", true},
		{3, "lan.example.net", false},
		{0, "global.example.net", true},
		{5, "nowhere.example.net", true}, // no servers on link 5
		{7, ".", true},
	}
	servers := []resolvedLinkAddr{{overlay, 2, []byte{100, 64, 0, 7}}, {3, 2, []byte{192, 0, 2, 53}}, {0, 2, []byte{192, 0, 2, 54}}, {7, 2, []byte{192, 0, 2, 55}}}
	err := otherLinkDomains(overlay, domains, servers, func(i int32) string { return names[i] })
	want := []string{
		"systemd-resolved has global domain ~global.example.net",
		"systemd-resolved link eth1 has domains ~example.net, lan.example.net",
		"systemd-resolved link 7 has domain ~.",
	}
	if got := Causes(err); !slices.Equal(got, want) {
		t.Errorf("causes:\n got %q\nwant %q", got, want)
	}
	if err := otherLinkDomains(overlay, domains[:1], servers, func(int32) string { return "" }); err != nil {
		t.Errorf("the overlay link's own domain: %v", err)
	}
}

// A cause cuts a long list of a link's domains short; the problem's
// detail, for the log, keeps every one.
func TestResolvedLogKeepsEveryDomain(t *testing.T) {
	const overlay = 9
	var domains []resolvedLinkDomain
	for _, d := range []string{"a.example.net", "b.example.net", "c.example.net", "d.example.net", "e.example.net"} {
		domains = append(domains, resolvedLinkDomain{3, d, true})
	}
	servers := []resolvedLinkAddr{{3, 2, []byte{192, 0, 2, 53}}}
	err := otherLinkDomains(overlay, domains, servers, func(int32) string { return "eth1" })
	want := []string{"systemd-resolved link eth1 has domains ~a.example.net, ~b.example.net, ~c.example.net and 2 more"}
	if got := Causes(err); !slices.Equal(got, want) {
		t.Errorf("causes %q, want %q", got, want)
	}
	if !strings.Contains(err.Error(), "~d.example.net, ~e.example.net") {
		t.Errorf("the log loses domains: %v", err)
	}
}

// An Update whose resolv.conf rewrite fails tells that failure once:
// systems joins its parts' errors, and resolv.conf's Problem holds the
// same error as its rewriting cause.
func TestAFailedUpdateSaysItsFailureOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, []byte(isp), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := setResolvConfTimed(path, "", testSystem, resolvConfTimes)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Restore() })
	failure := errors.New("no space left on the test's device")
	r.mu.Lock()
	r.rewrite = func(string, resolvConfFile, []byte, bool) error { return failure }
	r.mu.Unlock()
	sys := systems{r}
	next := testSystem
	next.Search = []string{"other.internal"}
	uerr := sys.Update(next)
	if !errors.Is(uerr, failure) {
		t.Fatalf("update: %v, want the rewrite's failure", uerr)
	}
	p := PointingFailedBeside(uerr, sys.Problem())
	if n := strings.Count(p.Error(), failure.Error()); n != 1 {
		t.Errorf("the failure told %d times: %v", n, p)
	}
	want := []string{"pointing the system's DNS at the node failed", "rewriting " + path + " failed"}
	if got := Causes(p); !slices.Equal(got, want) {
		t.Errorf("causes %q, want %q", got, want)
	}
}

// In systemd-resolved a Supplemental configuration is the space's domain
// as the link's routing-only domain, and not the default route: every
// other name stays with the other links. Their domains are no problem
// then, resolv.conf is never rewritten, and a Supplemental configuration
// needs its domains.
func TestResolvedSupplementalRoutesTheSpacesDomainAlone(t *testing.T) {
	c := testSystem
	c.Search, c.Routed = []string{"home.internal"}, []string{"home2.internal"}
	domains, defaultRoute := linkDomains(c)
	if !defaultRoute || !slices.Equal(domains, []resolvedDomain{{".", true}, {"home.internal", false}, {"home2.internal", true}}) {
		t.Errorf("all names: %v, default route %v", domains, defaultRoute)
	}
	c.Supplemental = true
	domains, defaultRoute = linkDomains(c)
	if defaultRoute || !slices.Equal(domains, []resolvedDomain{{"home.internal", true}}) {
		t.Errorf("supplemental: %v, default route %v", domains, defaultRoute)
	}
	r := newTestResolved(c, false, "")
	r.mu.Lock()
	p := r.problemNow() // without D-Bus: check is never reached
	r.mu.Unlock()
	if p != nil {
		t.Errorf("supplemental: %v", p)
	}
	for _, stub := range []bool{false, true} {
		for _, resolved := range []bool{false, true} {
			if rewritesResolvConf(c, stub, resolved) {
				t.Errorf("supplemental, stub %v, resolved running %v: resolv.conf rewritten", stub, resolved)
			}
		}
	}
	all := c
	all.Supplemental = false
	if !rewritesResolvConf(all, false, true) || !rewritesResolvConf(all, true, false) || rewritesResolvConf(all, true, true) {
		t.Error("all names: resolv.conf rewritten other than unless resolved's stub serves it")
	}
	c.Search = nil
	if _, err := SetSystem(c); err == nil {
		t.Error("a supplemental resolver without a domain was set")
	}
}
