//go:build lab

package lab_test

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

const (
	laptop = "laptop"
	phone  = "phone"
)

// joinTopology has the space's own machines, server-1, device-a (the admin's) and
// device-b, and two that aren't in it.
var joinTopology = lab.Upstream().With(
	lab.NodeSpec{Name: laptop, Networks: []string{lab.NetDevices}, Gateway: lab.Router},
	lab.NodeSpec{Name: phone, Networks: []string{lab.NetDevices}, Gateway: lab.Router},
).Only(lab.Router, lab.Server1, lab.Camouflage, lab.DeviceA, lab.DeviceB, laptop, phone)

// joinMember is a machine of the space, or a place until it has keys.
type joinMember struct {
	id        netmap.NodeID
	n         byte // of its overlay addresses
	name      string
	mapKey    netmap.NodePublicKey
	wireGuard netmap.WireGuardKey
	transport string
	secret    []byte
	placeEnds time.Time // zero for one that joined without a link
	declined  bool
	joined    bool
}

// joinAdmin is the admin's app: it holds the space's keys, makes links, reads
// requests and publishes maps.
type joinAdmin struct {
	l         *lab.Lab
	space     netmap.SpaceID
	signing   ed25519.PrivateKey
	recovery  ed25519.PublicKey
	key       netmap.NodePrivateKey
	reality   *ecdh.PrivateKey
	site      netip.AddrPort
	version   uint64
	server    *joinMember
	devices   []*joinMember
	serverRun *lab.Process
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func joinOverlay(n byte) (v4, v6 netip.Prefix) {
	return netip.PrefixFrom(netip.AddrFrom4([4]byte{100, 64, 0, n}), 10), netip.MustParsePrefix(fmt.Sprintf("fd00:1:2::%d/48", n))
}

// startJoinSpace starts the space with links's places in its map.
func startJoinSpace(t *testing.T, links ...*joinMember) *joinAdmin {
	t.Helper()
	l := lab.Start(t, joinTopology)
	_, signing, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	realityKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a := &joinAdmin{l: l, space: netmap.NewSpaceID(), signing: signing, recovery: randomBytes(ed25519.PublicKeySize), key: netmap.GenerateNodeKey(),
		reality: realityKey, site: lab.StartCamouflage(t, l)[0]}
	keys := map[string][]byte{}
	member := func(n byte, name string) *joinMember {
		m := &joinMember{id: netmap.NewNodeID(), n: n, name: name, transport: linksettings.UDP, secret: randomBytes(linksettings.MinSecretSize), joined: true}
		mapKey, wireGuard := netmap.GenerateNodeKey(), netmap.GenerateWireGuardKey()
		m.mapKey, m.wireGuard = mapKey.Public(), wireGuard.Public()
		keys[name] = joinKeyFile(keyfile.NodeKey(), m.id.String(), hex.EncodeToString(mapKey[:]), hex.EncodeToString(wireGuard[:]))
		return m
	}
	a.server = member(1, lab.Server1)
	a.devices = append([]*joinMember{member(2, lab.DeviceA), member(3, lab.DeviceB)}, links...)
	for i, m := range links {
		m.id, m.n = netmap.NewNodeID(), byte(4+i)
		m.secret = randomBytes(map[string]int{linksettings.UDP: linksettings.MinSecretSize, linksettings.Reality: linksettings.ShortIDSize}[m.transport])
	}
	trust := joinKeyFile(keyfile.SpacePublic(), a.space.String(), hex.EncodeToString(signing.Public().(ed25519.PublicKey)), hex.EncodeToString(a.recovery))
	envelope := a.build(t)
	for name, key := range keys {
		installSpace(t, l.Node(name), key, trust, envelope)
	}
	a.serverRun = startUp(t, l.Node(lab.Server1))
	for _, name := range []string{lab.DeviceA, lab.DeviceB} {
		startUp(t, l.Node(name))
		waitStatus(t, l.Node(name), linkUp)
	}
	return a
}

func joinKeyFile(layout keyfile.File, values ...string) []byte {
	var b strings.Builder
	for i, f := range layout.Fields() {
		fmt.Fprintf(&b, "%s: %q\n", f.Name, f.Format(values[i]))
	}
	return []byte(b.String())
}

func (a *joinAdmin) endpoint(t *testing.T, transport string, secret []byte) netmap.Endpoint {
	t.Helper()
	server := a.l.Node(lab.Server1).IPv4(lab.NetServers)
	if transport == linksettings.UDP {
		return netmap.Endpoint{Transport: transport, Address: netip.AddrPortFrom(server, 4500), Credential: secret}
	}
	settings, err := proto.Marshal(&transportv1.RealityDialSettings{ServerName: lab.CamouflageName, PublicKey: a.reality.PublicKey().Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	return netmap.Endpoint{Transport: transport, Address: netip.AddrPortFrom(server, 443), Credential: secret, Settings: settings}
}

func (a *joinAdmin) link(t *testing.T, m *joinMember) string {
	t.Helper()
	text, err := join.Link{Server: a.endpoint(t, m.transport, m.secret), Space: a.space,
		SigningKey: a.signing.Public().(ed25519.PublicKey), Admin: a.key.Public(), Until: m.placeEnds}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// build signs the space's next map: every machine reaches every other through the
// server.
func (a *joinAdmin) build(t *testing.T) []byte {
	t.Helper()
	listen, err := proto.Marshal(&transportv1.RealityListenSettings{PrivateKey: a.reality.Bytes(), Target: a.site.String(), ServerNames: []string{lab.CamouflageName}})
	if err != nil {
		t.Fatal(err)
	}
	node := func(m *joinMember, kind netmap.NodeKind) netmap.NodeSettings {
		v4, v6 := joinOverlay(m.n)
		return netmap.NodeSettings{ID: m.id, Kind: kind, IPv4: v4.Addr(), IPv6: v6.Addr(), IPv4Network: v4.Masked(), IPv6Network: v6.Masked()}
	}
	peer := func(m *joinMember, firstHop netmap.NodeID) netmap.Peer {
		v4, v6 := joinOverlay(m.n)
		return netmap.Peer{ID: m.id, WireGuardKey: m.wireGuard, Addresses: []netip.Addr{v4.Addr(), v6.Addr()}, Paths: []netmap.Path{{FirstHop: firstHop}}}
	}
	server := netmap.Section{Node: node(a.server, netmap.NodeServer)}
	server.Node.AllowIngress, server.Node.AllowRelay = true, true
	server.Node.Listeners = []netmap.Listener{
		{Transport: linksettings.UDP, Address: a.endpoint(t, linksettings.UDP, nil).Address},
		{Transport: linksettings.Reality, Address: a.endpoint(t, linksettings.Reality, nil).Address, Settings: listen},
	}
	var devices []netmap.Recipient
	for _, m := range a.devices {
		if !m.joined {
			server.Places = append(server.Places, netmap.Place{Node: m.id, Transport: m.transport, Credential: m.secret, Until: m.placeEnds, Declined: m.declined})
			continue
		}
		in := netmap.InboundLink{Peer: m.id, PeerKind: netmap.NodeDevice, Transport: m.transport, Credential: m.secret}
		if !m.placeEnds.IsZero() {
			in.Previous = &netmap.PreviousCredential{Credential: m.secret, Until: time.Now().Add(7 * 24 * time.Hour).Truncate(time.Second)}
			in.Credential = append([]byte("own-"), m.secret[4:]...)
		}
		server.Inbound = append(server.Inbound, in)
		server.Peers = append(server.Peers, peer(m, m.id))
		server.Routes = append(server.Routes, netmap.Route{Destination: m.id, NextHops: []netmap.NodeID{m.id}})
		s := netmap.Section{Node: node(m, netmap.NodeDevice), SpaceName: "home", Peers: []netmap.Peer{peer(a.server, a.server.id)},
			Links: []netmap.Link{{Peer: a.server.id, Endpoints: []netmap.Endpoint{a.endpoint(t, m.transport, in.Credential)}}}}
		s.Node.Name = m.name
		for _, other := range a.devices {
			if other.joined && other != m {
				p := peer(other, a.server.id)
				p.Name = other.name
				s.Peers = append(s.Peers, p)
			}
		}
		devices = append(devices, netmap.Recipient{Key: m.mapKey, Section: s})
	}
	a.version++
	envelope, err := netmap.Build(a.signing, netmap.Contents{SpaceID: a.space, Version: a.version, RecoveryKey: a.recovery,
		Recipients: append([]netmap.Recipient{{Key: a.server.mapKey, Section: server}}, devices...)})
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

// publish puts the next map on the admin's own machine, from where it spreads.
func (a *joinAdmin) publish(t *testing.T) {
	t.Helper()
	putMap(t, a.l.Node(lab.DeviceA), a.build(t))
}

// approve gives m's place to r's machine, under the name it asked for.
func (a *joinAdmin) approve(t *testing.T, m *joinMember, r join.Request) {
	t.Helper()
	m.mapKey, m.wireGuard, m.name, m.joined = r.MapKey, r.WireGuardKey, r.Name, true
	a.publish(t)
}

// request reads the request that waits at m's place.
func (a *joinAdmin) request(t *testing.T, from *lab.Node, m *joinMember) join.Request {
	t.Helper()
	var f struct {
		Name         string `json:"name"`
		Overlay      bool   `json:"overlay"`
		Tunnel       bool   `json:"tunnel"`
		MapKey       string `json:"map_private_key"`
		WireGuardKey string `json:"wireguard_private_key"`
	}
	if err := json.Unmarshal([]byte(from.MustExec(t, "cat", dataDir+"/join.json")), &f); err != nil {
		t.Fatal(err)
	}
	mapKey, err := netmap.ParseNodePrivateKey(f.MapKey)
	if err != nil {
		t.Fatal(err)
	}
	wireGuard, err := netmap.ParseWireGuardPrivateKey(f.WireGuardKey)
	if err != nil {
		t.Fatal(err)
	}
	return join.Request{Name: f.Name, Overlay: f.Overlay, Tunnel: f.Tunnel, MapKey: mapKey.Public(), WireGuardKey: wireGuard.Public()}
}

var joinCode = regexp.MustCompile(`\b\d{3} \d{3}\b`)

// shownCode is what the person at the machine reads out.
func shownCode(t *testing.T, p *lab.Process) string {
	t.Helper()
	var code string
	lab.Eventually(t, time.Minute, func() error {
		if code = joinCode.FindString(p.Output()); code == "" {
			return fmt.Errorf("no code in %q", p.Output())
		}
		return nil
	})
	return code
}

// ends waits for a join command to say how the joining ended.
func ends(t *testing.T, p *lab.Process, joined bool, says string) {
	t.Helper()
	select {
	case <-p.Done():
	case <-time.After(3 * time.Minute):
		t.Fatalf("not over after 3 minutes:\n%s", p.Output())
	}
	if err := p.Err(); (err == nil) != joined || !strings.Contains(p.Output(), says) {
		t.Fatalf("%v, want %q:\n%s", err, says, p.Output())
	}
}

// TestAMachineJoinsByALink: a machine that has thinkpol and nothing else opens a
// link, shows the code the admin sees, and once approved reaches another machine by
// its name, and is reached by its own. The links have the lab's delay and loss. Over
// reality the service, the server and then both restart while it waits, and both
// again as the approval is on its way.
func TestAMachineJoinsByALink(t *testing.T) {
	t.Parallel()
	for transport, restarts := range map[string]bool{linksettings.UDP: false, linksettings.Reality: true} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			place := &joinMember{transport: transport, placeEnds: time.Now().Add(7 * 24 * time.Hour).Truncate(time.Second)}
			a := startJoinSpace(t, place)
			machine, server := a.l.Node(laptop), a.l.Node(lab.Server1)
			service := startUp(t, machine)
			waitStatus(t, machine, problem("no_space"))

			window := machine.Start(t, "thinkpol", "join", a.link(t, place), "-name", "anns-laptop")
			code := shownCode(t, window)
			r := a.request(t, machine, place)
			if want := join.Code(a.space, place.secret, r.WireGuardKey, r.MapKey); code != want {
				t.Fatalf("the machine shows %s, the admin sees %s", code, want)
			}
			if !r.Overlay || !r.Tunnel || r.Name != "anns-laptop" {
				t.Errorf("it asked for %+v", r)
			}
			restart := func(p **lab.Process, n *lab.Node) { _ = (*p).Stop(); *p = startUp(t, n) }
			if restarts {
				restart(&service, machine)
				ends(t, window, false, "stopped")
				waitStatus(t, machine, problem("joining"))
				window = machine.Start(t, "thinkpol", "join")
				if again := shownCode(t, window); again != code {
					t.Fatalf("another code after the service's restart: %s, was %s", again, code)
				}
				restart(&a.serverRun, server)
				_, _ = service.Stop(), a.serverRun.Stop()
				a.approve(t, place, r)
				a.serverRun, service = startUp(t, server), startUp(t, machine)
				waitStatus(t, machine) // it answers
				window = machine.Start(t, "thinkpol", "join")
			} else {
				a.approve(t, place, r)
			}
			select {
			case <-window.Done():
			case <-time.After(3 * time.Minute):
				t.Fatalf("not over after 3 minutes:\n%s", window.Output())
			}
			// A window opened late may find the machine in its space already.
			if out := window.Output(); window.Err() != nil && (!restarts || !strings.Contains(out, "already in a space") && !strings.Contains(out, "isn't joining")) {
				t.Fatalf("%v:\n%s", window.Err(), out)
			}
			waitStatus(t, machine, inMode("device"), mapApplied(fmt.Sprint(a.version)), linkUp)
			reachesByName(t, machine, "device-b.home.tpol.internal", 3)
			waitStatus(t, a.l.Node(lab.DeviceB), mapApplied(fmt.Sprint(a.version)))
			reachesByName(t, a.l.Node(lab.DeviceB), "anns-laptop.home.tpol.internal", place.n)
			if out := machine.MustExec(t, "ls", dataDir); strings.Contains(out, "join.json") {
				t.Errorf("the link is still on disk: %s", out)
			}
			if _, err := cli(t, machine, []string{"thinkpol", "join", a.link(t, place)}); err == nil {
				t.Error("a machine in a space joined another")
			}
			if restarts {
				restart(&service, machine)
				waitStatus(t, machine, mapApplied(fmt.Sprint(a.version)), linkUp)
			}
		})
	}
}

func reachesByName(t *testing.T, from *lab.Node, name string, n byte) {
	t.Helper()
	v4, _ := joinOverlay(n)
	mustResolve(t, from, name, false, v4.Addr().String())
	ping(t, from, v4.Addr())
}

// TestALinkThatFailsSaysWhy: a link that was declined, that expires while the
// machine waits, and that another machine used first each say so, and leave the
// machine free to open the next one.
func TestALinkThatFailsSaysWhy(t *testing.T) {
	t.Parallel()
	week := time.Now().Add(7 * 24 * time.Hour).Truncate(time.Second)
	declined := &joinMember{transport: linksettings.Reality, placeEnds: week}
	short := &joinMember{transport: linksettings.Reality, placeEnds: time.Now().Add(90 * time.Second).Truncate(time.Second)}
	used := &joinMember{transport: linksettings.Reality, placeEnds: week}
	a := startJoinSpace(t, declined, short, used)
	first, second := a.l.Node(laptop), a.l.Node(phone)
	startUp(t, first)
	startUp(t, second)
	waitStatus(t, first, problem("no_space"))
	waitStatus(t, second, problem("no_space"))
	open := func(n *lab.Node, m *joinMember) *lab.Process {
		return n.Start(t, "thinkpol", "join", a.link(t, m))
	}

	window := open(first, declined)
	expiring := open(second, short)
	shownCode(t, window)
	shownCode(t, expiring)
	declined.declined = true
	a.publish(t)
	ends(t, window, false, "Not accepted.")

	window = open(first, used)
	shownCode(t, window)
	ends(t, expiring, false, "expired")
	ends(t, open(second, used), false, "already used")
	waitStatus(t, second, problem("no_space"))
}
