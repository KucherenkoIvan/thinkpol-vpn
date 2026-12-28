package servers

import (
	"bytes"
	"crypto/ed25519"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// With no dns_upstream an exit's resolver asks the default public
// resolvers: both families, IPv4 first, port 53, every one passing the
// worker's egress; with dns_upstream, the configured ones. The uplink
// here carries neither family, so the static order stands.
func TestAWorkerResolvesThroughTheDefaultPublicUpstreams(t *testing.T) {
	s, _, _ := onServer(t, false)
	want := []netip.AddrPort{
		netip.MustParseAddrPort("9.9.9.9:53"),
		netip.MustParseAddrPort("1.1.1.1:53"),
		netip.MustParseAddrPort("[2620:fe::fe]:53"),
		netip.MustParseAddrPort("[2606:4700:4700::1111]:53"),
	}
	if got := s.workerUpstreams(supervisor.EgressInfo{}); !slices.Equal(got, want) {
		t.Fatalf("defaults: %v, want %v", got, want)
	}
	s.DNSUpstreams = []netip.AddrPort{netip.MustParseAddrPort("198.51.100.53:53")}
	if got := s.workerUpstreams(supervisor.EgressInfo{}); !slices.Equal(got, s.DNSUpstreams) {
		t.Errorf("configured: %v", got)
	}
	s.DNS = false
	s.DNSUpstreams = nil
	if got := s.workerUpstreams(supervisor.EgressInfo{}); got != nil {
		t.Errorf("without DNS: %v", got)
	}
}

// The defaults are ordered for the uplink: when it carries exactly one
// family, that family's upstreams come first, so a single-family exit
// doesn't wait out a dead family's timeout ahead of a working upstream;
// with both or neither, the static order stands.
func TestTheDefaultUpstreamsFollowTheUplinkFamily(t *testing.T) {
	v4 := []netip.AddrPort{
		netip.MustParseAddrPort("9.9.9.9:53"), netip.MustParseAddrPort("1.1.1.1:53"),
	}
	v6 := []netip.AddrPort{
		netip.MustParseAddrPort("[2620:fe::fe]:53"), netip.MustParseAddrPort("[2606:4700:4700::1111]:53"),
	}
	static := append(slices.Clone(v4), v6...)
	for _, tc := range []struct {
		name   string
		egress supervisor.EgressInfo
		want   []netip.AddrPort
	}{
		{"both families", supervisor.EgressInfo{Uplink: "eth0", IPv4: true, IPv6: true}, static},
		{"ipv4 only", supervisor.EgressInfo{Uplink: "eth0", IPv4: true}, append(slices.Clone(v4), v6...)},
		{"ipv6 only", supervisor.EgressInfo{Uplink: "eth0", IPv6: true}, append(slices.Clone(v6), v4...)},
		{"no uplink", supervisor.EgressInfo{Err: "no default route"}, static},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := onServer(t, false)
			if got := s.workerUpstreams(tc.egress); !slices.Equal(got, tc.want) {
				t.Fatalf("%s: %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

// refusedCount is what the status is told of the refused upstreams.
type refusedCount struct {
	View
	n int
}

func (r *refusedCount) UpstreamsRefused(n int) { r.n = n }

// onServer is a server's Spaces, an exit's with egress, with ups as its configured upstreams;
// its log goes to the returned buffer.
func onServer(t *testing.T, egress bool, ups ...netip.AddrPort) (*Spaces, *refusedCount, *bytes.Buffer) {
	t.Helper()
	view, buf := &refusedCount{}, &bytes.Buffer{}
	return &Spaces{DNS: true, DNSUpstreams: ups, View: view, Commands: &usecases.MapCommands{Member: serving(t, egress)}, Log: slog.New(slog.NewTextHandler(buf, nil))}, view, buf
}

func serving(t *testing.T, egress bool) *domain.Membership {
	t.Helper()
	signer, signing, _ := ed25519.GenerateKey(nil)
	key, trust := netmap.GenerateNodeKey(), netmap.Trust{SpaceID: netmap.NewSpaceID(), SigningKey: signer}
	node := netmap.NodeSettings{ID: netmap.NodeID{1}, Switches: netmap.Switches{Ingress: true, Egress: egress},
		IPv4: netip.MustParseAddr("100.64.0.1"), IPv4Network: netip.MustParsePrefix("100.64.0.0/10"),
		IPv6: netip.MustParseAddr("fd00:1:2::1"), IPv6Network: netip.MustParsePrefix("fd00:1:2::/48")}
	b, err := netmap.Build(signing, netmap.Contents{SpaceID: trust.SpaceID, Version: 1, RecoveryKey: make([]byte, ed25519.PublicKeySize), Recipients: []netmap.Recipient{{Key: key.Public(), Section: netmap.Section{Node: node}}}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := netmap.Verify(b, trust)
	if err != nil {
		t.Fatal(err)
	}
	member, err := domain.NewMembership(m, key, node.ID, true, func(s netmap.Section) (netmap.Section, []domain.Rejected) { return s, nil })
	if err != nil {
		t.Fatal(err)
	}
	return member
}

// An exit whose every upstream the worker's egress refuses resolves
// nothing.
func TestAWorkerWithEveryUpstreamRefusedHasNone(t *testing.T) {
	s, view, _ := onServer(t, true, netip.MustParseAddrPort("192.168.1.53:53"), netip.MustParseAddrPort("169.254.169.254:53"))
	if ups := s.workerUpstreams(supervisor.EgressInfo{}); ups != nil {
		t.Fatalf("all refused, kept: %v", ups)
	}
	if view.n != 2 {
		t.Fatalf("status: %d", view.n)
	}
}

// An upstream the worker's egress refuses is not asked: it is named in
// the log, counted in the status and the health, and private_prefixes
// opens it. The log says each refused address once per change of the
// refused set, not on every apply.
func TestAnUpstreamTheEgressRefusesIsNotAskedAndNamed(t *testing.T) {
	private := netip.MustParseAddrPort("192.168.1.53:53")
	metadata := netip.MustParseAddrPort("169.254.169.254:53")
	// Azure's resolver, a metadata service EgressNotWorthAllowing names
	// and the likeliest host resolver on a cloud.
	azure := netip.MustParseAddrPort("168.63.129.16:53")
	// The mapped form of a metadata address is refused like its own.
	mappedMetadata := netip.MustParseAddrPort("[::ffff:169.254.169.254]:53")
	public := netip.MustParseAddrPort("9.9.9.9:53")
	s, view, buf := onServer(t, true, private, public, metadata, azure, mappedMetadata)
	if got := s.workerUpstreams(supervisor.EgressInfo{}); !slices.Equal(got, []netip.AddrPort{public}) {
		t.Fatalf("kept: %v", got)
	}
	for _, a := range []string{"192.168.1.53:53", "169.254.169.254:53", "[::ffff:169.254.169.254]:53", "168.63.129.16:53"} {
		if !strings.Contains(buf.String(), a) {
			t.Errorf("the log doesn't name the refused upstream %s:\n%s", a, buf.String())
		}
	}
	// The hint suggests private_prefixes for a private upstream, never
	// for a metadata one, mapped form included.
	for _, l := range strings.Split(buf.String(), "\n") {
		if !strings.Contains(l, "refuses the upstream") {
			continue
		}
		if strings.Contains(l, "169.254.169.254") || strings.Contains(l, "168.63.129.16") {
			if !strings.HasSuffix(l, "hint=egress.dns_upstream") {
				t.Errorf("the hint for a metadata address isn't the upstreams' key alone: %s", l)
			}
		} else if !strings.Contains(l, `hint="egress.dns_upstream or egress.private_prefixes"`) {
			t.Errorf("the hint for a private upstream doesn't name private_prefixes: %s", l)
		}
	}
	if view.n != 4 {
		t.Fatalf("status: %d", view.n)
	}

	// The same inputs again log nothing: the warning is once per change
	// of the refused set, not on every apply.
	before := buf.String()
	if got := s.workerUpstreams(supervisor.EgressInfo{}); !slices.Equal(got, []netip.AddrPort{public}) {
		t.Fatalf("kept: %v", got)
	}
	if n := strings.Count(buf.String(), "192.168.1.53:53"); n != 1 {
		t.Errorf("the refused upstream was logged %d times, want once", n)
	}

	// A change of the refused set logs the refused ones again.
	s.EgressAllowed = []netip.Prefix{netip.MustParsePrefix("192.168.0.0/16")}
	if got := s.workerUpstreams(supervisor.EgressInfo{}); !slices.Equal(got, []netip.AddrPort{private, public}) {
		t.Fatalf("with the prefix allowed, kept: %v", got)
	}
	if view.n != 3 {
		t.Fatalf("with the prefix allowed, status: %d", view.n)
	}
	if got := buf.String(); got == before {
		t.Errorf("the changed refused set was not logged again:\n%s", got)
	}
	if n := strings.Count(buf.String(), "169.254.169.254:53"); n != 2 {
		t.Errorf("169.254.169.254:53 logged %d times, want 2", n)
	}
	if n := strings.Count(buf.String(), "192.168.1.53:53"); n != 1 {
		t.Errorf("the no-longer-refused upstream was logged %d times, want once", n)
	}

	// Nothing refused clears the problem.
	s.DNSUpstreams = []netip.AddrPort{public}
	if got := s.workerUpstreams(supervisor.EgressInfo{}); !slices.Equal(got, []netip.AddrPort{public}) {
		t.Fatalf("kept: %v", got)
	}
	if view.n != 0 {
		t.Fatalf("after clearing: %d", view.n)
	}
}

// A node with egress off is not an exit: no node asks its resolver, so refused
// upstreams are neither counted in health nor logged, though the
// resolver still gets none of them.
func TestAServerWithoutEgressReportsNoRefusedUpstreams(t *testing.T) {
	s, view, buf := onServer(t, false, netip.MustParseAddrPort("192.168.1.53:53"), netip.MustParseAddrPort("9.9.9.9:53"))
	if got := s.workerUpstreams(supervisor.EgressInfo{}); !slices.Equal(got, []netip.AddrPort{netip.MustParseAddrPort("9.9.9.9:53")}) {
		t.Fatalf("kept: %v", got)
	}
	if view.n != 0 {
		t.Fatalf("a non-exit's status says refused upstreams: %d", view.n)
	}
	if strings.Contains(buf.String(), "refuses the upstream") {
		t.Errorf("a non-exit reported a refused upstream:\n%s", buf.String())
	}
}

// An exit that stops allowing egress reports nothing further: the count
// is cleared and the logged set forgotten, so egress allowed again warns
// about the same refused set from scratch.
func TestAnExitLosingEgressReportsNothingFurther(t *testing.T) {
	s, view, buf := onServer(t, true, netip.MustParseAddrPort("192.168.1.53:53"))
	if got := s.workerUpstreams(supervisor.EgressInfo{}); got != nil {
		t.Fatalf("the exit kept: %v", got)
	}
	if view.n != 1 {
		t.Fatalf("the exit's status: %d", view.n)
	}

	s.Commands.Member = serving(t, false)
	if got := s.workerUpstreams(supervisor.EgressInfo{}); got != nil {
		t.Fatalf("the non-exit kept: %v", got)
	}
	if view.n != 0 {
		t.Fatalf("the non-exit's status says refused upstreams: %d", view.n)
	}

	s.Commands.Member = serving(t, true)
	if got := s.workerUpstreams(supervisor.EgressInfo{}); got != nil {
		t.Fatalf("an exit again kept: %v", got)
	}
	if view.n != 1 {
		t.Fatalf("an exit again's status: %d", view.n)
	}
	if n := strings.Count(buf.String(), "refuses the upstream"); n != 2 {
		t.Errorf("the refused upstream was logged %d times, want twice", n)
	}
}
