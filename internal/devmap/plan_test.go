package devmap

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// Each spec's map, built, verified and opened with every node's key, prints
// as its golden file: the header, then every node's section as inspect
// shows it. Review a changed golden file as a change to what nodes know.
func TestGolden(t *testing.T) {
	for _, tt := range []struct {
		golden string
		f      func(*testing.T) fixture
	}{
		{"reference.golden", referenceFixture},
		{"m0.golden", labFixture},
	} {
		t.Run(tt.golden, func(t *testing.T) {
			f := tt.f(t)
			m, secs, names := f.sections(t, 7)
			var b bytes.Buffer
			if err := DescribeHeader(&b, m); err != nil {
				t.Fatal(err)
			}
			for _, n := range f.spec.Nodes {
				b.WriteString("\n# section of " + n.Name + "\n")
				if err := DescribeSection(&b, secs[n.Name], names); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join("testdata", tt.golden)
			if *update {
				if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if want := readFile(t, path); !bytes.Equal(b.Bytes(), want) {
				t.Errorf("output differs from %s (go test ./internal/devmap -run TestGolden -update):\n%s", path, b.String())
			}
		})
	}
}

// A node's section names exactly the nodes it shares a path with as an end
// (its peers), its neighbours on paths (its links, first and next hops),
// and the ends of the paths it relays on (its routes); and a link's secret
// is in its two ends' sections only.
func TestSectionsHoldOnlyWhatTheirNodeNeeds(t *testing.T) {
	for _, f := range []fixture{referenceFixture(t), labFixture(t)} {
		_, secs, names := f.sections(t, 1)
		id := map[string]netmap.NodeID{}
		for nid, name := range names {
			id[name] = nid
		}
		peers, neighbours, dests := map[string]set{}, map[string]set{}, map[string]set{}
		for _, n := range f.spec.Nodes {
			peers[n.Name], neighbours[n.Name], dests[n.Name] = set{}, set{}, set{}
		}
		for _, p := range f.spec.Paths {
			name := func(i int) string { return f.spec.Nodes[p.Nodes[i]].Name }
			last := len(p.Nodes) - 1
			peers[name(0)].add(id[name(last)])
			peers[name(last)].add(id[name(0)])
			for i := range p.Nodes {
				if i > 0 {
					neighbours[name(i)].add(id[name(i-1)])
				}
				if i < last {
					neighbours[name(i)].add(id[name(i+1)])
				}
				if i > 0 && i < last {
					dests[name(i)].add(id[name(0)], id[name(last)])
				}
			}
		}

		holders := map[string][]string{}
		for name, s := range secs {
			gotPeers, gotAdjacent, gotDests := set{}, set{}, set{}
			for _, p := range s.Peers {
				gotPeers.add(p.ID)
				for _, h := range p.Paths {
					if !neighbours[name][h.FirstHop] {
						t.Errorf("%s: first hop %s is not a neighbour", name, names.Of(h.FirstHop))
					}
				}
			}
			credentials := map[string]bool{}
			for _, l := range s.Links {
				gotAdjacent.add(l.Peer)
				for _, e := range l.Endpoints {
					credentials[string(e.Credential)] = true
				}
			}
			for _, in := range s.Inbound {
				gotAdjacent.add(in.Peer)
				credentials[string(in.Credential)] = true
			}
			for _, r := range s.Routes {
				gotDests.add(r.Destination)
				for _, h := range r.NextHops {
					if !neighbours[name][h] {
						t.Errorf("%s: next hop %s is not a neighbour", name, names.Of(h))
					}
				}
			}
			for c := range credentials {
				holders[c] = append(holders[c], name)
			}
			if !maps.Equal(gotPeers, peers[name]) || !maps.Equal(gotAdjacent, neighbours[name]) || !maps.Equal(gotDests, dests[name]) {
				t.Errorf("%s: peers %v, adjacent %v, routes %v; want %v, %v, %v",
					name, gotPeers, gotAdjacent, gotDests, peers[name], neighbours[name], dests[name])
			}
		}
		for _, h := range holders {
			if len(h) != 2 || !neighbours[h[0]][id[h[1]]] {
				t.Errorf("a link secret is held by %v, want exactly the link's two ends", h)
			}
		}
		links, err := Links(f.spec)
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		for _, l := range links {
			transports := map[string]bool{}
			for _, e := range f.spec.Nodes[l.To].Endpoints {
				transports[e.Transport] = true
			}
			want += len(transports)
		}
		if len(holders) != want {
			t.Errorf("%d link secrets, want one per link and transport the dialed node has: %d", len(holders), want)
		}
	}
}

type set map[netmap.NodeID]bool

func (s set) add(ids ...netmap.NodeID) {
	for _, id := range ids {
		s[id] = true
	}
}

// Paths between the same ends are alternatives in the order written, which
// is what failover follows; relays merge next hops the same way.
func TestFirstHopsFollowPathOrder(t *testing.T) {
	f := referenceFixture(t)
	_, secs, names := f.sections(t, 1)
	byName := func(name string) netmap.NodeID {
		for id, n := range names {
			if n == name {
				return id
			}
		}
		t.Fatalf("no %s", name)
		return netmap.NodeID{}
	}
	for _, p := range secs["device-a"].Peers {
		if p.ID != byName("device-b") {
			continue
		}
		got := []netmap.NodeID{}
		for _, h := range p.Paths {
			got = append(got, h.FirstHop)
		}
		if want := []netmap.NodeID{byName("server-1"), byName("server-2")}; !slices.Equal(got, want) {
			t.Fatalf("device-a's first hops to device-b %v, want server-1 then server-2", got)
		}
		return
	}
	t.Fatal("device-a has no peer device-b")
}

// A list stands for each of its members in the order written, at every node that
// chooses, and each member is linked to all of its neighbours.
func TestListsInAPath(t *testing.T) {
	const spec = `nodes:
  - {name: d, kind: device}
  - {name: ru1, kind: server, endpoints: ['udp://192.0.2.1:4500'], ingress: true, relay: true}
  - {name: ru2, kind: server, endpoints: ['udp://192.0.2.2:4500'], ingress: true, relay: true}
  - {name: mid1, kind: server, endpoints: ['udp://192.0.2.3:4500'], relay: true}
  - {name: mid2, kind: server, endpoints: ['udp://192.0.2.4:4500'], relay: true}
  - {name: nl, kind: server, endpoints: ['udp://192.0.2.5:4500'], egress: true}
paths:
  - [d, [ru2, ru1], [mid1, mid2], nl]
`
	_, secs, names := newFixture(t, "spec.yaml", []byte(spec), nil).sections(t, 1)
	list := func(ids []netmap.NodeID) string {
		var out []string
		for _, id := range ids {
			out = append(out, names[id])
		}
		return strings.Join(out, " ")
	}
	got := map[string]string{}
	for at, sec := range secs {
		for _, p := range sec.Peers {
			var hops []netmap.NodeID
			for _, h := range p.Paths {
				hops = append(hops, h.FirstHop)
			}
			got[at+" to "+names[p.ID]] = list(hops)
		}
		for _, r := range sec.Routes {
			got[at+" to "+names[r.Destination]] = list(r.NextHops)
		}
		var links []netmap.NodeID
		for _, l := range sec.Links {
			links = append(links, l.Peer)
		}
		got[at+" dials"] = list(links)
	}
	want := map[string]string{
		"d to nl": "ru2 ru1", "nl to d": "mid1 mid2",
		"ru1 to nl": "mid1 mid2", "ru2 to nl": "mid1 mid2", "ru1 to d": "d", "ru2 to d": "d",
		"mid1 to nl": "nl", "mid2 to nl": "nl", "mid1 to d": "ru2 ru1", "mid2 to d": "ru2 ru1",
		"d dials": "ru2 ru1", "ru1 dials": "mid1 mid2", "ru2 dials": "mid1 mid2", "mid1 dials": "nl", "mid2 dials": "nl", "nl dials": "",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

// The two ends of a path with a fastest entry know of it, and of the relays only
// the one whose next hop is an entry, which follows the device.
func TestAFastestEntryInAPath(t *testing.T) {
	const spec = `nodes:
  - {name: d, kind: device}
  - {name: other, kind: device}
  - {name: ru1, kind: server, endpoints: ['udp://192.0.2.1:4500'], ingress: true, relay: true}
  - {name: ru2, kind: server, endpoints: ['udp://192.0.2.2:4500'], ingress: true, relay: true}
  - {name: mid1, kind: server, endpoints: ['udp://192.0.2.3:4500'], relay: true}
  - {name: mid2, kind: server, endpoints: ['udp://192.0.2.4:4500'], relay: true}
  - {name: nl, kind: server, endpoints: ['udp://192.0.2.5:4500'], egress: true}
paths:
  - [d, {fastest: [ru2, ru1]}, mid1, mid2, nl]
  - [other, [ru2, ru1], mid1, mid2, nl]
`
	_, secs, names := newFixture(t, "spec.yaml", []byte(spec), nil).sections(t, 1)
	var got []string
	for at, sec := range secs {
		for _, p := range sec.Peers {
			if p.Fastest {
				got = append(got, at+" to "+names[p.ID])
			}
			if at == "d" && (len(p.Paths) != 2 || names[p.Paths[0].FirstHop] != "ru2") {
				t.Errorf("d's first hops are %v, want the list as written", p.Paths)
			}
		}
		for _, r := range sec.Routes {
			if r.Follow {
				got = append(got, at+" follows "+names[r.Destination])
			}
		}
	}
	slices.Sort(got)
	if want := []string{"d to nl", "mid1 follows d", "nl to d"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Every build seals afresh with fresh secrets, but a node keeps its id and
// addresses while its keys stay the same.
func TestRebuildKeepsIdentities(t *testing.T) {
	f := labFixture(t)
	a, err := Build(f.spec, f.keys, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Build(f.spec, f.keys, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	ma, _ := netmap.Verify(a, f.space.Trust())
	mb, _ := netmap.Verify(b, f.space.Trust())
	if err := netmap.Accept(ma, mb); err != nil {
		t.Fatalf("a node on the first build doesn't take the second: %v", err)
	}
	for name, k := range f.nodes {
		sa, err := ma.Open(k.Map)
		if err != nil {
			t.Fatal(err)
		}
		sb, err := mb.Open(k.Map)
		if err != nil {
			t.Fatal(err)
		}
		if sa.Node.ID != sb.Node.ID || sa.Node.IPv4 != sb.Node.IPv4 || sa.Node.IPv6 != sb.Node.IPv6 {
			t.Errorf("%s changed identity across builds", name)
		}
		if len(sa.Inbound) > 0 && bytes.Equal(sa.Inbound[0].Credential, sb.Inbound[0].Credential) {
			t.Errorf("%s: link secret reused across builds", name)
		}
	}
}

func TestPlanNeedsEveryNodesKeys(t *testing.T) {
	f := labFixture(t)
	delete(f.keys.Nodes, "device-b")
	pos := f.spec.Nodes[2].Pos
	if _, _, err := Plan(f.spec, f.keys, 1, nil); err == nil || err.Error() != fmt.Sprintf("m0.yaml:%d:%d: device-b: no public keys", pos.Line, pos.Col) {
		t.Fatalf("err %v", err)
	}
	f = labFixture(t)
	f.keys.Nodes["device-b"] = f.keys.Nodes["device-a"]
	if _, _, err := Plan(f.spec, f.keys, 1, nil); err == nil || err.Error() != fmt.Sprintf("m0.yaml:%d:%d: device-b: has the same keys as device-a", pos.Line, pos.Col) {
		t.Fatalf("err %v", err)
	}
	f = labFixture(t)
	b := f.keys.Nodes["device-b"]
	b.ID = f.keys.Nodes["device-a"].ID
	f.keys.Nodes["device-b"] = b
	if _, _, err := Plan(f.spec, f.keys, 1, nil); err == nil || err.Error() != fmt.Sprintf("m0.yaml:%d:%d: device-b: has the same node id as device-a", pos.Line, pos.Col) {
		t.Fatalf("err %v", err)
	}
}

func TestReferenceIsTheFormat(t *testing.T) {
	// Every field the parser knows appears in the reference spec.
	for _, field := range []string{"space:", "ipv4:", "ipv6:", "lists:", "file:", "nodes:", "name:", "kind:", "endpoints:", "listen:", "reality:", "target:", "server_names:", "ingress:", "relay:", "egress:", "paths:", "rules:", "chains: [", "chains:", "exit:", "presets:", "domestic:", "chain:"} {
		if !bytes.Contains([]byte(Reference), []byte("\n"+field)) && !bytes.Contains([]byte(Reference), []byte(" "+field)) {
			t.Errorf("reference spec lacks %s", field)
		}
	}
}

const fourServers = `nodes:
  - {name: a, kind: device}
  - {name: b, kind: device}
  - {name: c, kind: device}
  - name: s1
    kind: server
    endpoints: [udp://192.0.2.1:4500]
    ingress: true
    relay: true
  - name: s2
    kind: server
    endpoints: [udp://192.0.2.2:4500]
    ingress: true
    relay: true
`

// Two paths crossing the same relays in opposite directions would let s1
// and s2 hand a packet for b back and forth.
func TestForwardingLoopsAreRefused(t *testing.T) {
	spec := fourServers + "paths:\n  - [a, s1, s2, b]\n  - [c, s2, s1, b]\n"
	f := newFixture(t, "spec.yaml", []byte(spec), nil)
	_, _, err := Plan(f.spec, f.keys, 1, nil)
	if err == nil || !strings.Contains(err.Error(), "spec.yaml:17:5: the paths on lines 16 and 17 make a forwarding loop toward b: s1 → s2 → s1") {
		t.Fatalf("err %v", err)
	}

	// The same relays in the same direction, or toward different
	// destinations, are fine.
	for _, paths := range []string{
		"  - [a, s1, s2, b]\n  - [c, s1, s2, b]\n",
		"  - [a, s1, s2, b]\n  - [c, s2, s1, a]\n",
		"  - [a, s1, s2, b]\n  - [a, s2, b]\n  - [c, s2, s1, a]\n",
	} {
		f := newFixture(t, "spec.yaml", []byte(fourServers+"paths:\n"+paths), nil)
		if _, _, err := Plan(f.spec, f.keys, 1, nil); err != nil {
			t.Errorf("%q: %v", paths, err)
		}
	}
}

// A relay sends everything for one node to one next server, which drops what
// comes from a node it doesn't know.
func TestPathsThatCutEachOtherOffAreRefused(t *testing.T) {
	const nodes = `nodes:
  - {name: phone, kind: device}
  - {name: laptop, kind: device}
  - {name: e1, kind: server, endpoints: ['udp://192.0.2.1:4500'], ingress: true, relay: true}
  - {name: e2, kind: server, endpoints: ['udp://192.0.2.2:4500'], ingress: true, relay: true}
  - {name: m1, kind: server, endpoints: ['udp://192.0.2.3:4500'], ingress: true, relay: true}
  - {name: m2, kind: server, endpoints: ['udp://192.0.2.4:4500'], ingress: true, relay: true}
  - {name: m3, kind: server, endpoints: ['udp://192.0.2.5:4500'], relay: true}
  - {name: x1, kind: server, endpoints: ['udp://192.0.2.6:4500'], ingress: true, egress: true}
  - {name: x2, kind: server, endpoints: ['udp://192.0.2.7:4500'], ingress: true, egress: true}
paths:
`
	for _, tt := range []struct {
		name  string
		paths []string
		want  []string // what the error says; nil: the map builds
	}{
		{"another server each", []string{"phone, e1, m1, x1", "laptop, e1, m2, x1"},
			[]string{"spec.yaml:13:5: the paths on lines 12 and 13", "phone → e1 → m1 → x1; laptop → e1 → m2 → x1", "e1 sends everything for x1", "they share and x1"}},
		{"written from the exit", []string{"x1, m1, e1, phone", "x1, m2, e1, laptop"}, []string{"e1 sends everything for x1"}},
		{"one of the other's list", []string{"phone, e1, [m1, m2], x1", "laptop, e1, m1, x1"}, []string{"m2 drops what comes from laptop"}},
		{"one goes straight to the exit", []string{"phone, e1, x1", "laptop, e1, m1, x1"}, []string{"m1 drops what comes from phone"}},
		{"on the way back to a device", []string{"phone, e1, m1, x1", "phone, e2, m1, x2"}, []string{"m1 sends everything for phone", "e2 drops what comes from x1"}},
		{"past a server that knows the device", []string{"phone, e1, m1, x1", "laptop, e1, m2, m3, x1", "phone, m2, x2"}, []string{"m3 drops what comes from phone"}},

		{"the same list", []string{"phone, e1, [m1, m2], x1", "laptop, e1, [m1, m2], x1"}, nil},
		{"the same list in another order", []string{"phone, e1, [m1, m2], x1", "laptop, e1, [m2, m1], x1"}, nil},
		{"one of two entries", []string{"phone, [e1, e2], m1, x1", "laptop, e1, m1, x1"}, nil},
		{"several paths of one device", []string{"phone, e1, m1, x1", "phone, e1, m2, x1", "phone, e2, x1"}, nil},
		{"other entries", []string{"phone, e1, m1, x1", "laptop, e2, m2, x1"}, nil},
		{"other exits", []string{"phone, e1, m1, x1", "laptop, e1, m2, x2"}, nil},
		{"a fastest entry", []string{"phone, {fastest: [e1, e2]}, [m1, m2], x1", "laptop, [e2, e1], [m1, m2], x1"}, nil},
		{"device to device", []string{"phone, [e1, e2], laptop", "phone, e1, x1", "laptop, e2, x1"}, nil},
		{"the next server has the device on another path", []string{"phone, e1, m1, x1", "laptop, e1, m2, x1", "phone, m2, x2", "laptop, m1, x2"}, nil},
		{"the next server is linked to the device", []string{"phone, e1, m1, x1", "laptop, e1, m2, x1", "phone, m2", "laptop, m1"}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, "spec.yaml", []byte(nodes+"  - ["+strings.Join(tt.paths, "]\n  - [")+"]\n"), nil)
			_, _, err := Plan(f.spec, f.keys, 1, nil)
			if (err != nil) != (tt.want != nil) {
				t.Fatalf("err %v", err)
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err %v, want %q in it", err, want)
				}
			}
		})
	}
}

// What `dev map inspect` shows of a device's section never has the address
// of a server with ingress off, even one the device reaches through relays;
// the settings reach each server's own section.
func TestDevicesNeverSeeAnIngressOffServer(t *testing.T) {
	f := referenceFixture(t)
	_, secs, names := f.sections(t, 1)
	hidden := 0
	for _, n := range f.spec.Nodes {
		if n.Kind != netmap.NodeServer {
			continue
		}
		if got := secs[n.Name].Node; got.AllowIngress != n.Ingress || got.AllowEgress != n.Egress {
			t.Errorf("%s: section has ingress %v, egress %v; spec %v, %v", n.Name, got.AllowIngress, got.AllowEgress, n.Ingress, n.Egress)
		}
		if n.Ingress {
			continue
		}
		hidden++
		for _, d := range f.spec.Nodes {
			if d.Kind != netmap.NodeDevice {
				continue
			}
			var b bytes.Buffer
			if err := DescribeSection(&b, secs[d.Name], names); err != nil {
				t.Fatal(err)
			}
			for _, e := range n.Endpoints {
				if strings.Contains(b.String(), e.AddrPort.Addr().String()) {
					t.Errorf("%s's section has %s's address %v:\n%s", d.Name, n.Name, e.AddrPort.Addr(), b.String())
				}
			}
		}
	}
	if hidden == 0 {
		t.Fatal("the reference spec has no server with ingress off")
	}
}

func TestDevicesCantBeLinked(t *testing.T) {
	f := newFixture(t, "spec.yaml", []byte(fourServers+"paths:\n  - [a, b]\n"), nil)
	if _, _, err := Plan(f.spec, f.keys, 1, nil); err == nil || err.Error() != "spec.yaml:16:9: neither a nor b has endpoints, so neither can dial the other" {
		t.Fatalf("err %v", err)
	}
}

// Every device's section gets the space's rules and chains, so a device
// without a path to a chain's exit can't be planned.
func TestDevicesNeedAPathToEveryChainsExit(t *testing.T) {
	spec := `nodes:
  - {name: a, kind: device}
  - {name: b, kind: device}
  - name: s
    kind: server
    endpoints: [udp://192.0.2.1:4500]
    ingress: true
    relay: true
    egress: true
paths:
  - [a, s]
  - [b, s, a]
rules:
  - default -> chain:out
chains:
  - {name: out, exit: s}
`
	f := newFixture(t, "spec.yaml", []byte(spec), nil)
	if _, _, err := Plan(f.spec, f.keys, 1, nil); err == nil || !strings.Contains(err.Error(), "b: no path to s, the exit of chain out") {
		t.Fatalf("err %v", err)
	}
}

// A geoip rule goes to every device, so every device names its list.
func TestDevicesNeedTheListsOfGeoIPRules(t *testing.T) {
	spec := `lists:
  - {name: ru, file: ru.geoip}
nodes:
  - {name: a, kind: device, lists: [ru]}
  - {name: b, kind: device}
  - name: s
    kind: server
    endpoints: [udp://192.0.2.1:4500]
    ingress: true
    egress: true
paths:
  - [a, s]
  - [b, s]
rules:
  - geoip:ru -> direct
  - default -> chain:out
chains:
  - {name: out, exit: s}
`
	f := newFixture(t, "spec.yaml", []byte(spec), nil)
	if _, _, err := Plan(f.spec, f.keys, 1, nil); err == nil || !strings.Contains(err.Error(), "b: rule geoip:ru -> direct needs the list") {
		t.Fatalf("err %v", err)
	}
	f = newFixture(t, "spec.yaml", []byte(strings.Replace(spec, "{name: b, kind: device}", "{name: b, kind: device, lists: [ru]}", 1)), nil)
	if _, err := Build(f.spec, f.keys, 1, nil); err != nil {
		t.Fatal(err)
	}
}

func TestVersions(t *testing.T) {
	f := labFixture(t)
	for _, v := range []uint64{0, netmap.MaxVersion + 1} {
		if _, err := Build(f.spec, f.keys, v, nil); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("map version %d: must be from 1 to %d", v, uint64(netmap.MaxVersion))) {
			t.Errorf("version %d: %v", v, err)
		}
	}
	if _, err := Build(f.spec, f.keys, netmap.MaxVersion, nil); err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1_800_000_000, 0)
	future, err := Build(f.spec, f.keys, 1_900_000_000, nil)
	if err != nil {
		t.Fatal(err)
	}
	past, err := Build(f.spec, f.keys, 5, nil)
	if err != nil {
		t.Fatal(err)
	}
	foreign := labFixture(t)
	foreign.keys.Signing = ed25519.NewKeyFromSeed(make([]byte, 32))
	other, err := Build(foreign.spec, foreign.keys, 1_900_000_000, nil)
	if err != nil {
		t.Fatal(err)
	}
	trust := f.keys.Trust()
	for name, tt := range map[string]struct {
		previous []byte
		want     uint64
	}{
		"no map":          {nil, 1_800_000_000},
		"older map":       {past, 1_800_000_000},
		"newer map":       {future, 1_900_000_001},
		"another space's": {other, 1_800_000_000},
		"not a map":       {[]byte("junk"), 1_800_000_000},
	} {
		if got := NextVersion(now, tt.previous, trust); got != tt.want {
			t.Errorf("%s: %d, want %d", name, got, tt.want)
		}
	}
	if !bytes.Equal(trust.SigningKey, f.space.Trust().SigningKey) || !bytes.Equal(trust.RecoveryKey, f.space.Trust().RecoveryKey) || trust.SpaceID != f.space.ID {
		t.Fatal("Keys.Trust differs from the space's")
	}
}

// Inspect marks a device's link that a server with ingress off refuses: no
// map Build makes has one, but a map is read as it is.
func TestInspectMarksRefusedLinks(t *testing.T) {
	s := netmap.Section{
		MinReader: 1,
		Node:      netmap.NodeSettings{ID: netmap.NodeID{1}, Kind: netmap.NodeServer, AllowEgress: true},
		Inbound: []netmap.InboundLink{
			{Peer: netmap.NodeID{2}, PeerKind: netmap.NodeServer, Transport: "udp", Credential: []byte{1}},
			{Peer: netmap.NodeID{3}, PeerKind: netmap.NodeDevice, Transport: "udp", Credential: []byte{2}},
		},
	}
	var b bytes.Buffer
	if err := DescribeSection(&b, s, Names{}); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"ingress: off, relay: off, egress: on\nmin reader: 1\n",
		"0200000000000000, server\n",
		"0300000000000000, device (refused: ingress off)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
}

// Builds with one secrets seed give every link the same secret, whatever
// else changed; without one, fresh secrets every time.
func TestSeededSecretsRepeat(t *testing.T) {
	f := referenceFixture(t)
	f.spec.Lab = true
	// By dialer and dialed node, each link's credentials.
	type link struct{ from, to netmap.NodeID }
	secrets := func(s *Spec, from Secrets) map[link][][]byte {
		c, _, err := Plan(s, f.keys, 1, from)
		if err != nil {
			t.Fatal(err)
		}
		out := map[link][][]byte{}
		for _, r := range c.Recipients {
			for _, l := range r.Section.Links {
				for _, e := range l.Endpoints {
					k := link{r.Section.Node.ID, l.Peer}
					out[k] = append(out[k], e.Credential)
				}
			}
		}
		return out
	}
	same := func(a, b map[link][][]byte) bool {
		return maps.EqualFunc(a, b, func(x, y [][]byte) bool { return slices.EqualFunc(x, y, bytes.Equal) })
	}
	a := secrets(f.spec, seeded(t, f.spec, "lab"))
	if len(a) == 0 || !same(a, secrets(f.spec, seeded(t, f.spec, "lab"))) {
		t.Fatal("one seed, different secrets")
	}
	if same(a, secrets(f.spec, seeded(t, f.spec, "other"))) || same(a, secrets(f.spec, nil)) {
		t.Fatal("secrets repeat without the seed")
	}
	// A path fewer: the links that remain keep their secrets. (Not the
	// paths the chain's exit needs.)
	var kept map[link][][]byte
	for i := range f.spec.Paths {
		fewer := *f.spec
		fewer.Paths = slices.Delete(slices.Clone(f.spec.Paths), i, i+1)
		if _, _, err := Plan(&fewer, f.keys, 1, nil); err != nil {
			continue
		}
		if k := secrets(&fewer, seeded(t, f.spec, "lab")); len(k) < len(a) {
			kept = k
			break
		}
	}
	if kept == nil {
		t.Fatal("no path of the reference spec can go without a link going too")
	}
	for l, creds := range kept {
		if !slices.EqualFunc(creds, a[l], bytes.Equal) {
			t.Fatalf("the link %v changed its secret", l)
		}
	}
}

func seeded(t *testing.T, s *Spec, seed string) Secrets {
	t.Helper()
	secrets, err := InsecureSeededSecrets(s, seed)
	if err != nil {
		t.Fatal(err)
	}
	return secrets
}

// A secrets seed is refused for any spec that doesn't say `lab: true`,
// and saying it changes nothing in the map.
func TestASecretsSeedNeedsALabSpec(t *testing.T) {
	f := referenceFixture(t)
	if f.spec.Lab {
		t.Fatal("the reference spec is a lab's")
	}
	if _, err := InsecureSeededSecrets(f.spec, "lab"); !errors.Is(err, ErrNotLab) {
		t.Fatalf("a seed for a spec that isn't a lab's: %v", err)
	}
	plan := func(s *Spec) netmap.Contents {
		c, _, err := Plan(s, f.keys, 1, RandomSecrets(rand.NewChaCha8([32]byte{3})))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	lab := *f.spec
	lab.Lab = true
	if !reflect.DeepEqual(plan(f.spec), plan(&lab)) {
		t.Error("lab: true changed the map")
	}
	if _, err := InsecureSeededSecrets(&lab, "lab"); err != nil {
		t.Errorf("a seed for a lab spec: %v", err)
	}

	for text, want := range map[string]bool{"lab: true\n": true, "lab: false\n": false, "": false} {
		s, err := ParseSpec("x.yaml", []byte(text+"nodes:\n  - name: a\n    kind: device\n"), nil)
		if err != nil || s.Lab != want {
			t.Errorf("%q: lab %v, %v", text, s != nil && s.Lab, err)
		}
	}
	for _, text := range []string{"lab: yes\n", "lab: ${LAB}\n"} {
		_, err := ParseSpec("x.yaml", []byte(text+"nodes:\n  - name: a\n    kind: device\n"), func(string) (string, bool) { return "true", true })
		if err == nil || !strings.Contains(err.Error(), "neither true nor false") {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// A link's network MTU in the map is the smaller link_mtu of its two
// ends, on the dialer's endpoints and the listener's inbound link alike;
// a link of nodes that set none leaves it 0, the transport's default.
func TestLinksTakeTheSmallerLinkMTUOfTheirEnds(t *testing.T) {
	spec := `nodes:
  - name: s
    kind: server
    endpoints: [udp://192.0.2.1:4500, reality://192.0.2.1:443]
    reality: {target: 192.0.2.80:443, server_names: [www.example.net]}
    ingress: true
    link_mtu: 1450
  - {name: a, kind: device, link_mtu: 1400}
  - {name: b, kind: device, link_mtu: 1500}
  - {name: c, kind: device}
paths:
  - [a, s]
  - [b, s]
  - [c, s]
`
	f := newFixture(t, "spec.yaml", []byte(spec), nil)
	_, secs, _ := f.sections(t, 1)
	for dev, want := range map[string]uint32{"a": 1400, "b": 1450, "c": 1450} {
		for _, l := range secs[dev].Links {
			for _, e := range l.Endpoints {
				if e.LinkMTU != want {
					t.Errorf("%s's %s endpoint: link MTU %d, want %d", dev, e.Transport, e.LinkMTU, want)
				}
			}
		}
		id := f.keys.Nodes[dev].ID
		for _, in := range secs["s"].Inbound {
			if in.Peer == id && in.LinkMTU != want {
				t.Errorf("s's %s link from %s: link MTU %d, want %d", in.Transport, dev, in.LinkMTU, want)
			}
		}
	}
	f = newFixture(t, "spec.yaml", []byte(strings.ReplaceAll(spec, "link_mtu: 1450", "egress: false")), nil)
	_, secs, _ = f.sections(t, 1)
	if e := secs["c"].Links[0].Endpoints[0]; e.LinkMTU != 0 {
		t.Errorf("c's link, neither end setting link_mtu: %d, want 0", e.LinkMTU)
	}
}

// Relaying is explicit: a server inside a path needs relay: true, and its
// section then carries the role with its routes; a server only at paths'
// ends has neither.
func TestRelayIsExplicit(t *testing.T) {
	spec := `nodes:
  - {name: a, kind: device}
  - {name: b, kind: device}
  - name: s1
    kind: server
    endpoints: [udp://192.0.2.1:4500]
    ingress: true
    relay: ${S1_RELAY}
  - name: s2
    kind: server
    endpoints: [udp://192.0.2.2:4500]
    ingress: true
    relay: true
paths:
  - [a, s1, b]
  - [b, s2]
`
	off := map[string]string{"S1_RELAY": "false"}
	if _, err := ParseSpec("spec.yaml", []byte(spec), func(k string) (string, bool) { v, ok := off[k]; return v, ok }); err == nil ||
		!strings.Contains(err.Error(), "spec.yaml:15:9: s1 has relay off, so no path goes through it") {
		t.Fatalf("a path through s1 with relay off: err %v", err)
	}

	f := newFixture(t, "spec.yaml", []byte(spec), map[string]string{"S1_RELAY": "true"})
	contents, names, err := Plan(f.spec, f.keys, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range contents.Recipients {
		n := r.Section.Node
		switch name := names[n.ID]; name {
		case "s1":
			if !n.AllowRelay || len(r.Section.Routes) == 0 {
				t.Errorf("s1: relay %v, %d routes; want relay and routes", n.AllowRelay, len(r.Section.Routes))
			}
		case "s2":
			if !n.AllowRelay || len(r.Section.Routes) != 0 {
				t.Errorf("s2: relay %v, %d routes; want relay as written, no routes", n.AllowRelay, len(r.Section.Routes))
			}
		case "a", "b":
			if n.AllowRelay {
				t.Errorf("%s: relay on a device", name)
			}
		default:
			t.Errorf("unknown recipient %v", n.ID)
		}
	}
}

// Two chains with exits of their own, and a third only device b is allowed.
const chainsSpec = `nodes:
  - {name: a, kind: device}
  - {name: b, kind: device, chains: [us]}
  - name: entry
    kind: server
    endpoints: [reality://192.0.2.1:443]
    reality: {target: 192.0.2.80:443, server_names: [www.example.net]}
    ingress: true
    relay: true
  - name: middle
    kind: server
    endpoints: [udp://192.0.2.2:4500]
    relay: true
  - name: nl
    kind: server
    endpoints: [udp://192.0.2.3:4500]
    egress: true
  - name: de
    kind: server
    endpoints: [udp://192.0.2.4:4500]
    egress: true
  - name: us
    kind: server
    endpoints: [udp://192.0.2.5:4500]
    egress: true
paths:
  - [a, entry, middle, nl]
  - [b, entry, middle, nl]
  - [a, entry, de]
  - [b, entry, de]
  - [a, entry, us]
  - [b, entry, us]
rules:
  - cidr:203.0.113.0/24 -> chain:de
  - default -> direct
chains:
  - {name: nl, exit: nl}
  - {name: de, exit: de}
  - {name: us, exit: us}
presets:
  chain: nl
`

func chainNames(s netmap.Section) []string {
	var out []string
	for _, c := range s.Chains {
		out = append(out, c.Name)
	}
	return out
}

// A seized device gives away only the exits it uses: nothing in its section says
// that another one exists, and that exit doesn't know the device either.
func TestADeviceGetsOnlyItsChains(t *testing.T) {
	f := newFixture(t, "spec.yaml", []byte(chainsSpec), nil)
	_, secs, _ := f.sections(t, 1)
	for dev, want := range map[string][]string{"a": {"nl", "de"}, "b": {"nl", "de", "us"}} {
		if got := chainNames(secs[dev]); !slices.Equal(got, want) {
			t.Errorf("%s has chains %v, want %v", dev, got, want)
		}
	}
	section := func(name string) []byte { return fmt.Appendf(nil, "%+v", secs[name]) }
	// How many of a node's id, key and two addresses a section holds.
	mentions := func(in, of string) int {
		found := 0
		k, n, text := f.keys.Nodes[of], secs[of].Node, section(in)
		for _, v := range []any{k.ID, k.WireGuard, n.IPv4, n.IPv6} {
			if bytes.Contains(text, fmt.Appendf(nil, "%+v", v)) {
				found++
			}
		}
		return found
	}
	for _, c := range []struct {
		in, of string
		want   int
	}{{"a", "us", 0}, {"us", "a", 0}, {"b", "us", 4}, {"us", "b", 4}, {"a", "middle", 0}, {"a", "nl", 4}} {
		if got := mentions(c.in, c.of); got != c.want {
			t.Errorf("%s's section holds %d of %s's id, key and addresses, want %d", c.in, got, c.of, c.want)
		}
	}
	if bytes.Contains(section("a"), []byte("192.0.2.5")) {
		t.Error("a's section has us's address")
	}
	if p := secs["middle"].Peers; len(p) != 0 {
		t.Errorf("the middle relay has WireGuard peers: %v", p)
	}
}

// A preset's chain reaches the devices of a space that has no rules of its own.
func TestPresetsNeedNoSpaceRules(t *testing.T) {
	spec := strings.Replace(chainsSpec, "rules:\n  - cidr:203.0.113.0/24 -> chain:de\n  - default -> direct\n", "", 1)
	_, secs, _ := newFixture(t, "spec.yaml", []byte(spec), nil).sections(t, 1)
	if got := chainNames(secs["a"]); !slices.Equal(got, []string{"nl"}) || secs["a"].Presets.Chain != "nl" {
		t.Errorf("a has chains %v, presets %+v", got, secs["a"].Presets)
	}
}

// Both ends of a path keep to what the servers' links between them carry: a
// relay drops a longer packet without a word back.
func TestPathEndsKnowTheMTUOfTheServersLinks(t *testing.T) {
	_, secs, _ := newFixture(t, "spec.yaml", []byte(chainsSpec), nil).sections(t, 1)
	for name, want := range map[string]uint32{"a": 1280, "entry": 0, "middle": 0, "nl": 1280, "de": 0} {
		if got := secs[name].Node.MaxOverlayMTU; got != want {
			t.Errorf("%s: %d, want %d", name, got, want)
		}
	}
	narrow := strings.Replace(chainsSpec, "udp://192.0.2.3:4500]", "udp://192.0.2.3:4500]\n    link_mtu: 1400", 1)
	_, secs, _ = newFixture(t, "spec.yaml", []byte(narrow), nil).sections(t, 1)
	if got := secs["a"].Node.MaxOverlayMTU; got != 1220 {
		t.Errorf("a with a narrower last link: %d, want 1220", got)
	}
	if got := secs["nl"].Node.MaxOverlayMTU; got != 1280 {
		t.Errorf("nl, whose own link is the narrower one: %d, want 1280", got)
	}
}
