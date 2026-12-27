package agent

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

// testSpace is a two-node space: server a (ingress on) listens, device b
// dials it, and each is the other's WireGuard peer.
type testSpace struct {
	signing  ed25519.PrivateKey
	recovery ed25519.PublicKey
	id       netmap.SpaceID
	a, b     NodeKeys
	// listen is a's listener address on the memory network.
	listen netip.AddrPort
	secret []byte
	// blobs are the header's blobs; b's section names deviceBlobs.
	blobs, deviceBlobs []netmap.BlobRef
	// deviceRules are b's routing rules.
	deviceRules []netmap.Rule
	// deviceChains are the chains b's rules may use; a chain's exit must
	// be a, with serverEgress set.
	deviceChains []netmap.Chain
	serverEgress bool
	// devicePresets are what b's split tunnels are built from.
	devicePresets netmap.RulePresets
	// deviceSpaceName is b's section's space name: its resolver's zone.
	deviceSpaceName string
}

// everything allows whatever the test space's maps ask.
var everything = Allowed{Transports: []string{memory.Name}, Ingress: true, Relay: true, Egress: true}

var (
	testV4 = netip.MustParsePrefix("100.64.0.0/10")
	testV6 = netip.MustParsePrefix("fd00:1:2::/48")
)

func newTestSpace(t *testing.T) *testSpace {
	t.Helper()
	_, signing, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	recovery, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	node := func(n byte) NodeKeys {
		return NodeKeys{ID: netmap.NodeID{0, 0, 0, 0, 0, 0, 0, n}, Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	}
	return &testSpace{
		signing: signing, recovery: recovery, id: netmap.NewSpaceID(),
		a: node(1), b: node(2),
		listen: netip.MustParseAddrPort("192.0.2.1:4500"),
		secret: []byte("a link secret of the test space"),
	}
}

func (s *testSpace) trust() netmap.Trust {
	return netmap.Trust{SpaceID: s.id, SigningKey: s.signing.Public().(ed25519.PublicKey), RecoveryKey: s.recovery}
}

func overlay(n byte) (netip.Addr, netip.Addr) {
	return netip.AddrFrom4([4]byte{100, 64, 0, n}), netip.MustParseAddr(fmt.Sprintf("fd00:1:2::%d", n))
}

// sections are a's and b's sections, for a listening on s.listen.
func (s *testSpace) sections() (a, b netmap.Section) {
	a4, a6 := overlay(1)
	b4, b6 := overlay(2)
	a.Node = netmap.NodeSettings{ID: s.a.ID, Switches: netmap.Switches{Ingress: true}, IPv4: a4, IPv6: a6, IPv4Network: testV4, IPv6Network: testV6,
		Listeners: []netmap.Listener{{Transport: memory.Name, Address: s.listen}}}
	b.Node = netmap.NodeSettings{ID: s.b.ID, Switches: netmap.Switches{LAN: true, Tunnel: true}, IPv4: b4, IPv6: b6, IPv4Network: testV4, IPv6Network: testV6}
	a.Inbound = []netmap.InboundLink{{Peer: s.b.ID, Transport: memory.Name, Credential: s.secret}}
	b.Links = []netmap.Link{{Peer: s.a.ID, Endpoints: []netmap.Endpoint{{Transport: memory.Name, Address: s.listen, Credential: s.secret}}}}
	a.Peers = []netmap.Peer{{ID: s.b.ID, WireGuardKey: s.b.WireGuard.Public(), Addresses: []netip.Addr{b4, b6}, Paths: []netmap.Path{{FirstHop: s.b.ID}}}}
	b.Peers = []netmap.Peer{{ID: s.a.ID, WireGuardKey: s.a.WireGuard.Public(), Addresses: []netip.Addr{a4, a6}, Paths: []netmap.Path{{FirstHop: s.a.ID}}}}
	b.Blobs = s.deviceBlobs
	b.Rules = s.deviceRules
	b.Chains = s.deviceChains
	b.Presets = s.devicePresets
	b.SpaceName = s.deviceSpaceName
	a.Node.Egress = s.serverEgress
	return a, b
}

// member is what m makes of keys' node; edits change the section m gives it, and no
// later map's.
func membershipOf(t *testing.T, m *netmap.Map, keys NodeKeys, closedOff bool, allowed Allowed, edits ...func(*netmap.Section)) *domain.Membership {
	t.Helper()
	mem, err := domain.NewMembership(m, keys.Map, keys.ID, closedOff, func(sec netmap.Section) (netmap.Section, []Rejected) {
		sec, left := allowed.narrow(sec)
		for _, edit := range edits {
			edit(&sec)
		}
		edits = nil
		return sec, left
	})
	if err != nil {
		t.Fatal(err)
	}
	return mem
}

// bRelays asks of b what only a node that runs closed off does.
func bRelays(_, b *netmap.Section) { b.Node.Switches = netmap.Switches{Relay: true} }

// build signs a map of the space at version.
func (s *testSpace) build(t *testing.T, version uint64) []byte {
	t.Helper()
	return s.buildEditing(t, version, s.a, func(*netmap.Section) {})
}

// buildEditing signs a map at version whose section for who (a's or b's)
// is changed by edit.
func (s *testSpace) buildEditing(t *testing.T, version uint64, who NodeKeys, edit func(*netmap.Section)) []byte {
	t.Helper()
	if who != s.a && who != s.b {
		t.Fatalf("the edited node %v is neither of the space's two", who.ID)
	}
	return s.buildBoth(t, version, func(a, b *netmap.Section) {
		if who == s.b {
			a = b
		}
		edit(a)
	})
}

// buildBoth signs a map at version whose sections are changed by edit.
func (s *testSpace) buildBoth(t *testing.T, version uint64, edit func(a, b *netmap.Section)) []byte {
	t.Helper()
	a, b := s.sections()
	edit(&a, &b)
	env, err := netmap.Build(s.signing, netmap.Contents{
		SpaceID: s.id, Version: version, RecoveryKey: s.recovery, Blobs: s.blobs,
		Recipients: []netmap.Recipient{{Key: s.a.Map.Public(), Section: a}, {Key: s.b.Map.Public(), Section: b}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// buildNewerReader signs a map at version whose section for who needs a newer
// reader than this build: the sealed section opened, its min_reader (its
// first field) raised, and sealed and signed again. The schema is
// netmap's alone, so this edits the wire bytes.
func (s *testSpace) buildNewerReader(t *testing.T, version uint64, who NodeKeys) []byte {
	t.Helper()
	env := s.build(t, version)
	_, _, n := protowire.ConsumeTag(env)
	body, _ := protowire.ConsumeBytes(env[n:])
	pub, marked := who.Map.Public(), false
	for rest := body; len(rest) > 0; {
		num, typ, n := protowire.ConsumeTag(rest)
		size := protowire.ConsumeFieldValue(num, typ, rest[n:])
		if size < 0 {
			t.Fatal(protowire.ParseError(size))
		}
		field := rest[n : n+size]
		rest = rest[n+size:]
		if num != 3 { // Body.sections
			continue
		}
		msg, _ := protowire.ConsumeBytes(field)
		_, _, n = protowire.ConsumeTag(msg)
		sealed, _ := protowire.ConsumeBytes(msg[n:])
		plain, ok := box.OpenAnonymous(nil, sealed, (*[32]byte)(&pub), (*[32]byte)(&who.Map))
		if !ok {
			continue
		}
		if !bytes.HasPrefix(plain, []byte{1 << 3, netmap.SectionReader}) {
			t.Fatalf("the section starts with % x, not its min_reader", plain[:2])
		}
		plain[1]++
		again, err := box.SealAnonymous(nil, plain, (*[32]byte)(&pub), nil)
		if err != nil {
			t.Fatal(err)
		}
		copy(sealed, again) // the same length, inside body
		marked = true
	}
	if !marked {
		t.Fatalf("no section for %v", who.ID)
	}
	return s.sign(t, body)
}

// buildFormatOne signs a map at version whose body says format 1 (its first field).
func (s *testSpace) buildFormatOne(t *testing.T, version uint64) []byte {
	t.Helper()
	env := s.build(t, version)
	_, _, n := protowire.ConsumeTag(env)
	body, _ := protowire.ConsumeBytes(env[n:])
	if !bytes.HasPrefix(body, []byte{1 << 3, netmap.Format}) {
		t.Fatalf("the body starts with % x, not its format", body[:2])
	}
	body[1] = 1
	return s.sign(t, body)
}

// sign makes an envelope of body.
func (s *testSpace) sign(t *testing.T, body []byte) []byte {
	t.Helper()
	sig, err := s.signing.Sign(nil, body, &ed25519.Options{Context: "thinkpol-vpn netmap v1"})
	if err != nil {
		t.Fatal(err)
	}
	env := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), body)
	return protowire.AppendBytes(protowire.AppendTag(env, 2, protowire.BytesType), sig)
}

// buildWithout signs a map at version from which gone was removed: the
// other node alone, without its links to gone.
func (s *testSpace) buildWithout(t *testing.T, version uint64, gone NodeKeys) []byte {
	t.Helper()
	a, b := s.sections()
	stay, key := a, s.a.Map
	if gone == s.a {
		stay, key = b, s.b.Map
	}
	stay.Peers, stay.Links, stay.Inbound = nil, nil, nil
	env, err := netmap.Build(s.signing, netmap.Contents{
		SpaceID: s.id, Version: version, RecoveryKey: s.recovery, Blobs: s.blobs,
		Recipients: []netmap.Recipient{{Key: key.Public(), Section: stay}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func (s *testSpace) verified(t *testing.T, version uint64) *netmap.Map {
	t.Helper()
	m, err := netmap.Verify(s.build(t, version), s.trust())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// nodeDir lays out node k's space with a map at version, in a tree of its own that
// located finds: no config.json, preferences or cache.
func (s *testSpace) nodeDir(t *testing.T, k NodeKeys, version uint64) string {
	t.Helper()
	root := filepath.Join(trusteddirtest.TempDir(t), "node")
	dir := located(root).spaceDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, NodeKeyFile), nodeKeyText(k), 0o600)
	writeFile(t, filepath.Join(dir, TrustFile), trustText(s.trust()), 0o600)
	writeFile(t, filepath.Join(dir, MapFileName), s.build(t, version), 0o600)
	return root
}

// located puts a node's places under root.
func located(root string) Config {
	return Config{ConfigPath: filepath.Join(root, "etc", ConfigFile), DataDir: filepath.Join(root, "data"), CacheDir: filepath.Join(root, "cache")}
}

// withConfig writes the config.json of the node under root, which it returns.
func withConfig(t *testing.T, root, file string) string {
	t.Helper()
	path := located(root).ConfigPath
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, []byte(file), 0o600)
	return root
}

func writePreferences(t *testing.T, c Config, p *preferencesv1.Preferences) {
	t.Helper()
	data, err := proto.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(c.DataDir, PreferencesFile), data, 0o600)
}

// storedPreferences is what a restart reads: no choices without a file.
func storedPreferences(t *testing.T, c Config) *preferencesv1.Preferences {
	t.Helper()
	d, err := openTrustedDir(c.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	p, err := readPreferences(d)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// writeFile writes with exactly perm, whatever the umask.
func writeFile(t *testing.T, path string, data []byte, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

// withList gives the space a GeoIP list named name: in the header, and
// named in device b's section. It returns the list's bytes and b's
// reference.
func (s *testSpace) withList(t *testing.T, name string, prefixes ...string) ([]byte, netmap.BlobRef) {
	t.Helper()
	var lb lists.Builder
	for _, p := range prefixes {
		if err := lb.AddPrefix(netip.MustParsePrefix(p)); err != nil {
			t.Fatal(err)
		}
	}
	set, _ := lb.Build()
	data := set.Blob()
	ref := netmap.BlobRef{Kind: netmap.BlobGeoIP, SHA256: sha256.Sum256(data), Size: uint64(len(data))}
	s.blobs = append(s.blobs, ref)
	ref.Name = name
	s.deviceBlobs = append(s.deviceBlobs, ref)
	return data, ref
}

// heardEvents records a node's events.
type heardEvents struct {
	mu  sync.Mutex
	evs []Event
	// asserted is the last list are matched: no other event may come.
	asserted []Event
	checked  bool
}

// newHeardEvents records events; once t's later cleanups ran (the node
// stopped), the events heard must be the last list are matched.
func newHeardEvents(t *testing.T) *heardEvents {
	h := &heardEvents{}
	t.Cleanup(func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.checked && !slices.Equal(h.evs, h.asserted) {
			t.Errorf("events %v, want %v and nothing more", h.evs, h.asserted)
		}
	})
	return h
}

func (h *heardEvents) add(ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.evs = append(h.evs, ev)
}

func (h *heardEvents) get() []Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.evs)
}

// are waits until the events heard are want.
func (h *heardEvents) are(t *testing.T, want ...Event) {
	t.Helper()
	h.mu.Lock()
	h.asserted, h.checked = want, true
	h.mu.Unlock()
	within(func() bool { return len(h.get()) >= len(want) })
	if got := h.get(); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
}

// buildEditing edits the section of the node it names and no other's:
// an edit of b changes b's section, a's stays as it was.
func TestBuildEditingEditsTheNamedNode(t *testing.T) {
	s := newTestSpace(t)
	m, err := netmap.Verify(s.buildEditing(t, 2, s.b, func(sec *netmap.Section) { sec.Node.IPv4 = netip.MustParseAddr("100.64.0.9") }), s.trust())
	if err != nil {
		t.Fatal(err)
	}
	aSec, err := openSection(m, s.a)
	if err != nil {
		t.Fatal(err)
	}
	bSec, err := openSection(m, s.b)
	if err != nil {
		t.Fatal(err)
	}
	if bSec.Node.IPv4 != netip.MustParseAddr("100.64.0.9") {
		t.Error("the edit didn't reach b's section")
	}
	if aSec.Node.IPv4 == netip.MustParseAddr("100.64.0.9") {
		t.Error("the edit reached a's section")
	}
}
