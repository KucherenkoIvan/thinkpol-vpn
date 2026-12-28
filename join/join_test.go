package join

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	joinv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/join/v1"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

// The generator: no key has a small order, and any 32 bytes do for the rest.
var testKey = append([]byte{9}, make([]byte, 31)...)

func marshal(t testing.TB, m proto.Message) []byte {
	t.Helper()
	b, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func realityLink(t testing.TB) Link {
	return Link{
		Server: netmap.Endpoint{
			Transport: linksettings.Reality, Address: netip.MustParseAddrPort("192.0.2.1:443"), Credential: []byte("8 bytes!"),
			Settings: marshal(t, &transportv1.RealityDialSettings{ServerName: "www.example.net", PublicKey: testKey}),
		},
		Space: netmap.SpaceID{1, 2, 3}, SigningKey: bytes.Repeat([]byte{7}, ed25519.PublicKeySize),
		Admin: netmap.NodePublicKey(testKey), Until: time.Unix(1_800_000_000, 0),
	}
}

func udpLink() Link {
	l := Link{
		Server: netmap.Endpoint{
			Transport: linksettings.UDP, Address: netip.MustParseAddrPort("[2001:db8::1]:4500"),
			Credential: make([]byte, linksettings.MinSecretSize), Shaping: []byte{1},
		},
		Space: netmap.SpaceID{1}, SigningKey: make([]byte, ed25519.PublicKeySize), Admin: netmap.NodePublicKey(testKey), Until: time.Unix(1, 0), // long ago
	}
	return l
}

// p2pLink leads to a home computer, by three STUN servers and five relays.
func p2pLink(t testing.TB) Link {
	l := udpLink()
	l.Server = netmap.Endpoint{
		Transport: linksettings.P2P, Credential: testKey,
		Settings: linksettings.P2PSettings(netip.MustParseAddr("100.100.0.1")),
	}
	l.ServerKey = netmap.WireGuardKey(testKey)
	for i := range byte(3) {
		l.Outside.STUN = append(l.Outside.STUN, netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 0, 2, i}), 3478))
	}
	for i := range byte(5) {
		l.Outside.NostrRelays = append(l.Outside.NostrRelays, netmap.NostrRelay{
			URL: "wss://relay" + string('a'+rune(i)) + ".example.net", Address: netip.AddrPortFrom(netip.AddrFrom4([4]byte{198, 51, 100, i}), 443),
		})
	}
	return l
}

func TestLinkRoundTrip(t *testing.T) {
	for _, want := range []Link{realityLink(t), udpLink(), p2pLink(t)} {
		text, err := want.Encode()
		if err != nil {
			t.Fatal(err)
		}
		// as a chat or a mail may hand it over
		wrapped := " " + text[:40] + "\r\n  " + text[40:90] + "\n" + text[90:] + "\n"
		for _, in := range []string{text, wrapped} {
			got, err := ParseLink(in)
			if err != nil {
				t.Fatalf("%q: %v", in, err)
			}
			if again, err := got.Encode(); err != nil || again != text || !got.Until.Equal(want.Until) || got.Server.Address != want.Server.Address ||
				got.ServerKey != want.ServerKey || !reflect.DeepEqual(got.Outside, want.Outside) {
				t.Errorf("got %+v (%v), want %+v", got, err, want)
			}
		}
	}
	// what the design promises: fits a message, and a QR code
	if text, _ := realityLink(t).Encode(); len(text) > 300 {
		t.Errorf("a reality link has %d characters", len(text))
	}
	if text, _ := p2pLink(t).Encode(); len(text) > 600 {
		t.Errorf("a link to a home computer has %d characters", len(text))
	}
}

func TestParseLinkRefusesDamage(t *testing.T) {
	text, err := realityLink(t).Encode()
	if err != nil {
		t.Fatal(err)
	}
	// Until is written last, so every cut loses at least part of it.
	for n := range len(text) {
		if _, err := ParseLink(text[:n]); !errors.Is(err, ErrLink) {
			t.Fatalf("cut to %d characters: %v", n, err)
		}
	}
	for _, in := range []string{"https://example.net/", "x" + text, text + "!", text + "=", text + strings.Repeat("A", maxLink)} {
		if _, err := ParseLink(in); !errors.Is(err, ErrLink) {
			t.Errorf("%.40q...: %v", in, err)
		}
	}
}

func TestLinkNeedsEveryPart(t *testing.T) {
	for name, change := range map[string]func(*Link){
		"no address":            func(l *Link) { l.Server.Address = netip.AddrPort{} },
		"unspecified address":   func(l *Link) { l.Server.Address = netip.MustParseAddrPort("0.0.0.0:443") },
		"no port":               func(l *Link) { l.Server.Address = netip.MustParseAddrPort("192.0.2.1:0") },
		"address with a zone":   func(l *Link) { l.Server.Address = netip.MustParseAddrPort("[fe80::1%eth0]:443") },
		"IPv4-mapped address":   func(l *Link) { l.Server.Address = netip.MustParseAddrPort("[::ffff:192.0.2.1]:443") },
		"unknown transport":     func(l *Link) { l.Server.Transport = "carrier-pigeon" },
		"no secret":             func(l *Link) { l.Server.Credential = nil },
		"no settings":           func(l *Link) { l.Server.Settings = nil },
		"no space":              func(l *Link) { l.Space = netmap.SpaceID{} },
		"no signing key":        func(l *Link) { l.SigningKey = nil },
		"no admin key":          func(l *Link) { l.Admin = netmap.NodePublicKey{} },
		"no end":                func(l *Link) { l.Until = time.Unix(0, 0) },
		"longer than any other": func(l *Link) { l.Server.Shaping = make([]byte, maxLink) },
	} {
		l := realityLink(t)
		change(&l)
		if _, err := l.Encode(); !errors.Is(err, ErrLink) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, change := range map[string]func(*Link){
		"an address":          func(l *Link) { l.Server.Address = netip.MustParseAddrPort("192.0.2.1:443") },
		"no server key":       func(l *Link) { l.ServerKey = netmap.WireGuardKey{} },
		"no STUN server":      func(l *Link) { l.Outside.STUN = nil },
		"no relay":            func(l *Link) { l.Outside.NostrRelays = nil },
		"a relay without TLS": func(l *Link) { l.Outside.NostrRelays[0].URL = "ws://relay.example.net" },
		"no secret":           func(l *Link) { l.Server.Credential = nil },
		"a longer secret":     func(l *Link) { l.Server.Credential = make([]byte, 33) },
		"over reality":        func(l *Link) { l.Server = realityLink(t).Server },
	} {
		l := p2pLink(t)
		change(&l)
		if _, err := l.Encode(); !errors.Is(err, ErrLink) {
			t.Errorf("to a home computer, %s: %v", name, err)
		}
	}
	// a reader checks for itself
	for name, change := range map[string]func(*joinv1.Link){
		"short space id":  func(pb *joinv1.Link) { pb.SpaceId = pb.SpaceId[1:] },
		"short admin key": func(pb *joinv1.Link) { pb.AdminPublicKey = pb.AdminPublicKey[1:] },
		"long sign key":   func(pb *joinv1.Link) { pb.SigningPublicKey = append(pb.SigningPublicKey, 0) },
		"broken address":  func(pb *joinv1.Link) { pb.Address = pb.Address[1:] },
		"no secret":       func(pb *joinv1.Link) { pb.Credential = nil },
		"negative end":    func(pb *joinv1.Link) { pb.Until = -1 },
	} {
		pb := linkProto(t, realityLink(t))
		change(pb)
		if _, err := ParseLink(linkText(t, pb, nil)); !errors.Is(err, ErrLink) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := ParseLink(linkText(t, linkProto(t, realityLink(t)), unknownField)); err != nil {
		t.Errorf("a newer link's field: %v", err)
	}
}

// unknownField is one a newer version may add.
var unknownField = protowire.AppendString(protowire.AppendTag(nil, 1000, protowire.BytesType), "news")

func linkProto(t testing.TB, l Link) *joinv1.Link {
	t.Helper()
	text, err := l.Encode()
	if err != nil {
		t.Fatal(err)
	}
	var pb joinv1.Link
	b, err := linkEncoding.DecodeString(strings.TrimPrefix(text, linkPrefix))
	if err != nil || proto.Unmarshal(b, &pb) != nil {
		t.Fatal("its own link doesn't decode")
	}
	return &pb
}

func linkText(t testing.TB, pb *joinv1.Link, more []byte) string {
	return linkPrefix + linkEncoding.EncodeToString(append(marshal(t, pb), more...))
}

func adminKey() (netmap.NodePrivateKey, netmap.NodePublicKey) {
	k := netmap.GenerateNodeKey()
	return k, k.Public()
}

func testRequest() Request {
	return Request{
		WireGuardKey: netmap.WireGuardKey{1}, MapKey: netmap.NodePublicKey(testKey),
		Host: "Ann's laptop", System: "linux/amd64", Version: "v0.5.0", Name: "ann", LAN: true,
	}
}

func TestRequestRoundTrip(t *testing.T) {
	key, public := adminKey()
	longest := testRequest()
	long := strings.Repeat("я", maxText/2)
	longest.Host, longest.System, longest.Version, longest.Name = long, long, long, long
	longest.Tunnel = true
	shortest := testRequest()
	shortest.Host, shortest.System, shortest.Version, shortest.Name = "", "", "", ""
	for _, want := range []Request{testRequest(), longest, shortest} {
		sealed, err := want.Seal(public)
		if err != nil {
			t.Fatal(err)
		}
		if len(sealed) != SealedSize {
			t.Errorf("sealed to %d bytes, want %d", len(sealed), SealedSize)
		}
		if got, err := OpenRequest(key, sealed); err != nil || got != want {
			t.Errorf("got %+v (%v), want %+v", got, err, want)
		}
	}
}

func TestRequestAsksForSomething(t *testing.T) {
	_, public := adminKey()
	r := testRequest()
	r.LAN = false
	if _, err := r.Seal(public); !errors.Is(err, ErrNothingAsked) {
		t.Errorf("err = %v", err)
	}
}

func sealRaw(t testing.TB, public netmap.NodePublicKey, padded []byte) []byte {
	t.Helper()
	b, err := box.SealAnonymous(nil, padded, (*[32]byte)(&public), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestOpenRequestTrustsNothing: whoever has the link may seal anything.
func TestOpenRequestTrustsNothing(t *testing.T) {
	key, public := adminKey()
	const room = SealedSize - box.AnonymousOverhead
	good := func() *joinv1.Request {
		return &joinv1.Request{WireguardPublicKey: bytes.Repeat([]byte{1}, 32), MapPublicKey: testKey, Lan: true}
	}
	crafted := func(change func(*joinv1.Request)) []byte {
		pb := good()
		change(pb)
		return sealRaw(t, public, pad(marshal(t, pb), room))
	}
	sealed := crafted(func(*joinv1.Request) {})
	if _, err := OpenRequest(key, sealed); err != nil {
		t.Fatalf("control: %v", err)
	}
	other, _ := adminKey()
	if _, err := OpenRequest(other, sealed); !errors.Is(err, ErrRequest) {
		t.Errorf("another admin's key: %v", err)
	}
	damaged := bytes.Clone(sealed)
	damaged[200] ^= 1
	for name, in := range map[string][]byte{
		"damaged":              damaged,
		"cut":                  sealed[:SealedSize-1],
		"longer":               append(bytes.Clone(sealed), 0),
		"empty":                nil,
		"another size inside":  sealRaw(t, public, pad(marshal(t, good()), room-1)),
		"no padding marker":    sealRaw(t, public, make([]byte, room)),
		"not protobuf":         sealRaw(t, public, pad([]byte{0xff, 0xff}, room)),
		"no WireGuard key":     crafted(func(pb *joinv1.Request) { pb.WireguardPublicKey = nil }),
		"zero WireGuard key":   crafted(func(pb *joinv1.Request) { pb.WireguardPublicKey = make([]byte, 32) }),
		"short map key":        crafted(func(pb *joinv1.Request) { pb.MapPublicKey = testKey[1:] }),
		"map key of low order": crafted(func(pb *joinv1.Request) { pb.MapPublicKey = append([]byte{1}, make([]byte, 31)...) }),
	} {
		if _, err := OpenRequest(key, in); !errors.Is(err, ErrRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}

	r, err := OpenRequest(key, crafted(func(pb *joinv1.Request) {
		pb.Host = "a\x1b[2J\nb\u202ec" // clears a terminal, breaks a line, turns text around
		pb.Name = strings.Repeat("я", 100)
	}))
	if err != nil || r.Host != "a[2Jbc" || r.Name != strings.Repeat("я", maxText/2) {
		t.Errorf("host %q, name %q, %v", r.Host, r.Name, err)
	}
	if _, err := OpenRequest(key, sealRaw(t, public, pad(append(marshal(t, good()), unknownField...), room))); err != nil {
		t.Errorf("a newer request's field: %v", err)
	}
}

// TestCode: every machine must compute the same digits, whatever its CPU.
func TestCode(t *testing.T) {
	space, secret := netmap.SpaceID{1, 2, 3}, []byte("8 bytes!")
	if got := Code(space, secret, netmap.WireGuardKey{4}, netmap.NodePublicKey{5}); got != "756 415" {
		t.Errorf("code %q", got)
	}
}

func TestCodeIsOfAllItsInputs(t *testing.T) {
	type in struct {
		space     netmap.SpaceID
		secret    string
		wireGuard netmap.WireGuardKey
		mapKey    netmap.NodePublicKey
	}
	seen := make(map[string]in)
	for _, i := range []in{
		{}, {space: netmap.SpaceID{1}}, {secret: "x"}, {wireGuard: netmap.WireGuardKey{1}}, {mapKey: netmap.NodePublicKey{1}},
	} {
		c := code(i.space, []byte(i.secret), i.wireGuard, i.mapKey, 1, 8)
		if other, ok := seen[c]; ok {
			t.Errorf("%+v and %+v have the code %s", i, other, c)
		}
		if len(c) != 7 || c[3] != ' ' {
			t.Errorf("code %q", c)
		}
		seen[c] = i
	}
}

func testApproval() *Approval {
	return &Approval{
		Node: netmap.NodeID{1}, IPv4: netip.MustParsePrefix("100.100.0.7/16"), IPv6: netip.MustParsePrefix("fd12:3456:789a::7/48"),
		Server: netmap.NodeID{2}, ServerKey: netmap.WireGuardKey{3},
		ServerAddresses: []netip.Addr{netip.MustParseAddr("100.100.0.1"), netip.MustParseAddr("fd12:3456:789a::1")},
	}
}

func TestAskAndAnswerRoundTrip(t *testing.T) {
	ask := Ask{Machine: MachineTag(netmap.WireGuardKey{1}), Sealed: [SealedSize]byte{1, 2, 3}}
	if b := ask.Encode(); len(b) != AskSize {
		t.Errorf("an ask of %d bytes", len(b))
	} else if got, err := DecodeAsk(b); err != nil || got != ask {
		t.Errorf("ask: %v", err)
	}
	if MachineTag(netmap.WireGuardKey{1}) == MachineTag(netmap.WireGuardKey{2}) {
		t.Error("two machines, one tag")
	}
	for _, want := range []Answer{{Outcome: Kept}, {Outcome: Used}, {Approved, testApproval()}, {Outcome: Declined}, {Outcome: Ended}} {
		b, err := want.Encode()
		if err != nil || len(b) != AnswerSize {
			t.Fatalf("%v: %d bytes, %v", want.Outcome, len(b), err)
		}
		if got, err := DecodeAnswer(b); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v (%v), want %+v", got, err, want)
		}
	}
}

func TestApprovalHasTheSpacesNameIfItFits(t *testing.T) {
	for name, want := range map[string]string{"home": "home", "": "", strings.Repeat("a", 63): "", "\x1b[2J": ""} {
		a := testApproval()
		a.SealedCredential, a.SpaceName = make([]byte, 80), name
		b, err := Answer{Approved, a}.Encode()
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		if got, err := DecodeAnswer(b); err != nil || got.Approval.SpaceName != want {
			t.Errorf("%q: got %+v, %v", name, got.Approval, err)
		}
	}
}

func TestApprovalKeepsTheMachinesSecret(t *testing.T) {
	machine, other := netmap.GenerateWireGuardKey(), netmap.GenerateWireGuardKey()
	secret := bytes.Repeat([]byte{5}, 32)
	a := testApproval()
	var err error
	if a.SealedCredential, err = SealCredential(machine.Public(), secret); err != nil {
		t.Fatal(err)
	}
	b, err := Answer{Approved, a}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeAnswer(b)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := got.Approval.Credential(machine); err != nil || !bytes.Equal(c, secret) {
		t.Errorf("the machine reads %x, %v", c, err)
	}
	if c, err := got.Approval.Credential(other); err == nil {
		t.Errorf("another machine reads %x", c)
	}
}

func TestAskAndAnswerRefusals(t *testing.T) {
	for _, n := range []int{0, AskSize - 1, AskSize + 1} {
		if _, err := DecodeAsk(make([]byte, n)); err == nil {
			t.Errorf("an ask of %d bytes", n)
		}
	}
	approval := func(change func(*Approval)) []byte {
		p := testApproval()
		change(p)
		b, err := Answer{Approved, p}.Encode()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	raw := func(pb *joinv1.Answer) []byte { return pad(marshal(t, pb), AnswerSize) }
	for name, in := range map[string][]byte{
		"empty":                        nil,
		"zeros":                        make([]byte, AnswerSize),
		"another size":                 pad(marshal(t, &joinv1.Answer{Outcome: 1}), AnswerSize+1),
		"no outcome":                   raw(&joinv1.Answer{}),
		"unknown outcome":              raw(&joinv1.Answer{Outcome: 6}),
		"an outcome past a byte":       raw(&joinv1.Answer{Outcome: 256 + 1}),
		"approved without an approval": raw(&joinv1.Answer{Outcome: 3}),
		"kept with an approval":        raw(&joinv1.Answer{Outcome: 1, Approval: &joinv1.Approval{}}),
		"an empty approval":            raw(&joinv1.Answer{Outcome: 3, Approval: &joinv1.Approval{}}),
		"no node":                      approval(func(p *Approval) { p.Node = netmap.NodeID{} }),
		"the node is the server":       approval(func(p *Approval) { p.Node = p.Server }),
		"no server key":                approval(func(p *Approval) { p.ServerKey = netmap.WireGuardKey{} }),
		"addresses the wrong way":      approval(func(p *Approval) { p.IPv4, p.IPv6 = p.IPv6, p.IPv4 }),
		"a public address":             approval(func(p *Approval) { p.IPv4 = netip.MustParsePrefix("192.0.2.7/16") }),
		"the whole internet":           approval(func(p *Approval) { p.IPv4 = netip.MustParsePrefix("100.100.0.7/0") }),
		"no server address":            approval(func(p *Approval) { p.ServerAddresses = nil }),
		"a server address outside":     approval(func(p *Approval) { p.ServerAddresses[0] = netip.MustParseAddr("192.0.2.1") }),
	} {
		if a, err := DecodeAnswer(in); err == nil {
			t.Errorf("%s: taken as %+v", name, a)
		}
	}
}

func FuzzParseLink(f *testing.F) {
	for _, l := range []Link{realityLink(f), udpLink(), p2pLink(f)} {
		text, err := l.Encode()
		if err != nil {
			f.Fatal(err)
		}
		f.Add(text)
	}
	f.Add(linkPrefix)
	f.Fuzz(func(t *testing.T, text string) {
		l, err := ParseLink(text)
		if err != nil {
			return
		}
		again, err := l.Encode()
		if err != nil {
			t.Fatalf("read but not written: %v", err)
		}
		if l2, err := ParseLink(again); err != nil || !reflect.DeepEqual(l, l2) {
			t.Fatalf("%+v became %+v (%v)", l, l2, err)
		}
	})
}

// FuzzOpenRequest fuzzes what is inside the box: outside it, nothing opens.
func FuzzOpenRequest(f *testing.F) {
	key, public := adminKey()
	const room = SealedSize - box.AnonymousOverhead
	f.Add(marshal(f, &joinv1.Request{WireguardPublicKey: testKey, MapPublicKey: testKey, Host: "a\u202eb", Tunnel: true}))
	f.Fuzz(func(t *testing.T, inside []byte) {
		if len(inside) >= room {
			return
		}
		r, err := OpenRequest(key, sealRaw(t, public, pad(inside, room)))
		if err != nil {
			return
		}
		for _, s := range []string{r.Host, r.System, r.Version, r.Name} {
			if s != clean(s) || len(s) > maxText {
				t.Fatalf("not fit to show: %q", s)
			}
		}
		if !r.LAN && !r.Tunnel {
			return
		}
		sealed, err := r.Seal(public)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := OpenRequest(key, sealed); err != nil || got != r {
			t.Fatalf("%+v became %+v (%v)", r, got, err)
		}
	})
}

func FuzzDecodeAnswer(f *testing.F) {
	for _, a := range []Answer{{Outcome: Kept}, {Approved, testApproval()}} {
		b, err := a.Encode()
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		a, err := DecodeAnswer(b)
		if err != nil {
			return
		}
		again, err := a.Encode()
		if err != nil {
			return // more server addresses than fit when written afresh
		}
		if got, err := DecodeAnswer(again); err != nil || !reflect.DeepEqual(got, a) {
			t.Fatalf("%+v became %+v (%v)", a, got, err)
		}
	})
}
