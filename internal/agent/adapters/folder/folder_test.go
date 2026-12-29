package folder

import (
	"crypto/ed25519"
	"errors"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

func newSpace(t *testing.T) Space {
	t.Helper()
	signing, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return Space{
		Keys:  keyfile.NodeKeys{ID: netmap.NodeID{1, 2, 3}, Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()},
		Trust: netmap.Trust{SpaceID: netmap.NewSpaceID(), SigningKey: signing, RecoveryKey: signing}, Map: []byte("a map, which nobody here checks"),
	}
}

func newFolder(t *testing.T) Folder {
	t.Helper()
	return In(filepath.Join(trusteddirtest.TempDir(t), "data"))
}

func writeFile(t *testing.T, path string, data []byte, perm os.FileMode) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, data, perm), os.Chmod(path, perm)); err != nil {
		t.Fatal(err)
	}
}

func TestWhatWasSavedIsLoaded(t *testing.T) {
	f, s := newFolder(t), newSpace(t)
	if err := f.Save(s); err != nil {
		t.Fatal(err)
	}
	m := LinkMemory{f, s.Trust.SpaceID, slog.New(slog.DiscardHandler)}
	if b := m.Load(); b != nil {
		t.Errorf("a link memory of %q in no file", b)
	}
	m.Save([]byte("first"))
	m.Save([]byte("second"))
	if b := m.Load(); string(b) != "second" {
		t.Errorf("the link memory is %q", b)
	}
	c, err := f.Load(f.Seeds())
	if err != nil || !reflect.DeepEqual(c.Space, s) || len(c.Unexpected) != 0 || c.OwnMapUnused {
		t.Errorf("%+v, %v, want %+v", c, err, s)
	}
}

func TestAJoinRecordComesBack(t *testing.T) {
	f, s := newFolder(t), newSpace(t)
	if _, err := f.JoinRecord(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("without one: %v", err)
	}
	r := domain.JoinRecord{JoinRequest: domain.JoinRequest{Link: "a link", Name: "laptop", LAN: true, KillSwitch: true, ConnectOnBoot: new(true), AllowLocalNetwork: new(false)},
		JoinKeys: domain.JoinKeys{Map: s.Keys.Map, WireGuard: s.Keys.WireGuard}, Kept: true}
	if err := f.SaveJoinRecord(r); err != nil {
		t.Fatal(err)
	}
	if got, err := f.JoinRecord(); err != nil || !reflect.DeepEqual(*got, r) {
		t.Errorf("%+v, %v", got, err)
	}
}

func writePreferences(t *testing.T, f Folder, p *preferencesv1.Preferences) *Choices {
	t.Helper()
	data, err := proto.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.space(), PreferencesFile), data, 0o600)
	return storedChoices(t, f)
}

func storedChoices(t *testing.T, f Folder) *Choices {
	t.Helper()
	c, err := f.Choices()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Every choice is there after a restart, beside the ones made before; the zero TransportChoice
// is none any more.
func TestChoicesAreKept(t *testing.T) {
	f := newFolder(t)
	entry, other := netmap.NodeID{1}, netmap.NodeID{2}
	list := []netmap.Rule{}
	for prefix, action := range map[string]netmap.Action{"192.0.2.0/25": netmap.Direct, "192.0.2.128/25": rules.ToExit, "2001:db8::/32": netmap.Block} {
		list = append(list, netmap.Rule{Match: netmap.Match{Kind: netmap.MatchCIDR, Prefix: netip.MustParsePrefix(prefix)}, Action: action})
	}
	list = append(list, netmap.Rule{Match: netmap.Match{Kind: netmap.MatchDomainSuffix, Value: "a.example"}, Action: netmap.Direct})
	want := domain.Choices{}
	for i, change := range []func(*domain.Choices){
		func(c *domain.Choices) { c.ConnectOnBoot = new(true) },
		func(c *domain.Choices) { c.KillSwitch = new(true) },
		func(c *domain.Choices) { c.KillSwitch = new(false) },
		func(c *domain.Choices) { c.AllowLocalNetwork = new(true) },
		func(c *domain.Choices) { c.Mode = new(domain.ModeLAN) },
		func(c *domain.Choices) { c.Mode = new(domain.ModeTunnel) },
		func(c *domain.Choices) { c.SplitTunnel = new(rules.SplitTunnelOff) },
		func(c *domain.Choices) { c.SplitTunnel = new(rules.SplitTunnelDomesticDirect) },
		func(c *domain.Choices) { c.SplitTunnel = new(rules.SplitTunnelSpace) },
		func(c *domain.Choices) { c.Exit = new("nl") },
		func(c *domain.Choices) { c.AddressRules = &list },
		func(c *domain.Choices) { c.AddressRules = new([]netmap.Rule(nil)) },
		func(c *domain.Choices) { c.Apps = &[]string{"org.example.a", "org.example.b"} },
		func(c *domain.Choices) { c.Apps = new([]string(nil)) },
		func(c *domain.Choices) {
			c.Transports = domain.TransportChoices{entry: {Off: true}, other: {Order: []string{"udp", "reality"}}}
		},
	} {
		var one domain.Choices
		change(&one)
		change(&want)
		if err := storedChoices(t, f).Change(one); err != nil {
			t.Fatal(err)
		}
		if got := storedChoices(t, f).Get(); !reflect.DeepEqual(got, want) {
			t.Fatalf("after change %d: %+v, want %+v", i, got, want)
		}
	}
	if err := storedChoices(t, f).Change(domain.Choices{Exit: new(""), Transports: domain.TransportChoices{entry: {}}}); err != nil {
		t.Fatal(err)
	}
	want.Exit = new("")
	delete(want.Transports, entry)
	if got := storedChoices(t, f).Get(); !reflect.DeepEqual(got, want) {
		t.Errorf("with two taken back: %+v, want %+v", got, want)
	}
}

// A choice that the next start couldn't read isn't stored.
func TestChoicesFitTheFile(t *testing.T) {
	f := newFolder(t)
	if err := storedChoices(t, f).Change(domain.Choices{Apps: new(slices.Repeat([]string{"org.example.app"}, 5000))}); err == nil {
		t.Error("stored")
	}
	if got := storedChoices(t, f).Get(); got.Apps != nil {
		t.Errorf("%d apps", len(*got.Apps))
	}
}

// What an older binary doesn't know stays in the file it rewrites, a field and a
// split tunnel both.
func TestARewriteKeepsWhatANewerBinaryWrote(t *testing.T) {
	f := newFolder(t)
	newer := &preferencesv1.Preferences{SplitTunnel: preferencesv1.SplitTunnel(99).Enum()}
	newer.ProtoReflect().SetUnknown(protowire.AppendString(protowire.AppendTag(nil, 1000, protowire.BytesType), "from later"))
	if err := writePreferences(t, f, newer).Change(domain.Choices{Exit: new("nl")}); err != nil {
		t.Fatal(err)
	}
	newer.Exit = new("nl")
	if got := storedChoices(t, f).space.stored; !proto.Equal(got, newer) {
		t.Errorf("stored %v, want %v", got, newer)
	}
}

// A newer binary's choices, read by this one, let nothing out.
func TestChoicesOfANewerBinaryLetNothingOut(t *testing.T) {
	got := writePreferences(t, newFolder(t), &preferencesv1.Preferences{
		SplitTunnel: preferencesv1.SplitTunnel(99).Enum(), Mode: preferencesv1.RouteScope(99).Enum(),
		AddressRules: &preferencesv1.AddressRules{Rules: []*preferencesv1.AddressRule{{Prefix: "192.0.2.0/24", Action: preferencesv1.AddressAction(99)}}},
	}).Get()
	blocked := []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchCIDR, Prefix: netip.MustParsePrefix("192.0.2.0/24")}, Action: netmap.Block}}
	if want := (domain.Choices{SplitTunnel: new(rules.SplitTunnelOff), Mode: new(domain.ModeTunnel), AddressRules: &blocked}); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, want %+v", got, want)
	}
}

// Choices that can't be read are an error: read as none, they could turn the kill
// switch off.
func TestCorruptPreferencesAreRefused(t *testing.T) {
	for name, data := range map[string][]byte{"cut short": {0x18}, "text": []byte("{\"kill_switch\": true}"), "empty": {}, "too large": make([]byte, preferencesLimit+1)} {
		f := newFolder(t)
		if err := f.Save(newSpace(t)); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(f.Data, PreferencesFile)
		writeFile(t, path, data, 0o600)
		_, alone := f.Choices()
		_, start := f.Load(f.Seeds())
		for _, err := range []error{alone, start} {
			if !errors.As(err, new(*ConfigError)) || !strings.Contains(err.Error(), path) {
				t.Errorf("%s: %v, want a ConfigError naming %s", name, err, path)
			}
		}
	}
}

// Setting a machine up again after a recovery brings a public file with another
// signing key.
func TestKeysStayInARecoveredSpace(t *testing.T) {
	f, trust := newFolder(t), newSpace(t).Trust
	first, err := f.MakeKeys(keyfile.TrustText(trust))
	if err != nil {
		t.Fatal(err)
	}
	recovered, another := trust, trust
	recovered.SigningKey, another.SpaceID = newSpace(t).Trust.SigningKey, netmap.NewSpaceID()
	if again, err := f.MakeKeys(keyfile.TrustText(recovered)); err != nil || string(again) != string(first) {
		t.Errorf("the node's public file was\n%s\nis\n%s\n%v", first, again, err)
	}
	if _, err := f.MakeKeys(keyfile.TrustText(another)); err == nil {
		t.Error("a node of another space was taken over")
	}
}
