//go:build linux && !android

package dataplane_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// labRaiseHold is the lab engines' overlay MTU raise hold, short so a
// test waits little for a raise.
const labRaiseHold = 200 * time.Millisecond

// namespace creates a network namespace for the test and returns its name.
func namespace(t *testing.T, prefix string) string {
	t.Helper()
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	name := prefix + "-" + hex.EncodeToString(b)
	if out, err := exec.Command("ip", "netns", "add", name).CombinedOutput(); err != nil {
		t.Fatalf("ip netns add: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if out, err := exec.Command("ip", "netns", "del", name).CombinedOutput(); err != nil {
			t.Errorf("ip netns del: %v: %s", err, out)
		}
	})
	return name
}

func inNamespace(ns string, args ...string) ([]byte, error) {
	return exec.Command("ip", append([]string{"netns", "exec", ns}, args...)...).CombinedOutput()
}

// addressEvents follows ns's address and link changes (ip -o monitor) from
// the moment it returns until the test ends: one line per event.
func addressEvents(t *testing.T, ns string) <-chan string {
	t.Helper()
	cmd := exec.Command("ip", "netns", "exec", ns, "ip", "-o", "monitor", "address", "link")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		for sc := bufio.NewScanner(out); sc.Scan(); {
			lines <- sc.Text()
		}
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		for range lines {
		}
		_ = cmd.Wait()
	})
	// ip prints nothing once it listens, so an address it reports says
	// it does; one added before it listened goes unreported, and is added
	// again.
	const marker = "192.0.2.147/32"
	ip := func(args ...string) {
		t.Helper()
		if out, err := inNamespace(ns, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	for deadline := time.Now().Add(wait); ; {
		ip("ip", "addr", "add", marker, "dev", "lo")
		seen, _, ended := lineWithin(lines, func(l string) bool { return strings.Contains(l, marker) }, 200*time.Millisecond)
		ip("ip", "addr", "del", marker, "dev", "lo")
		if seen {
			break
		}
		if ended || time.Now().After(deadline) {
			t.Fatalf("the address monitor never reported %s", marker)
		}
	}
	return lines
}

// waitForLine reads lines until one matches, failing the test after wait.
func waitForLine(t *testing.T, lines <-chan string, match func(string) bool, what string) {
	t.Helper()
	found, seen, ended := lineWithin(lines, match, wait)
	switch {
	case ended:
		t.Fatalf("waiting for %s: the monitor ended; it reported:\n%s", what, strings.Join(seen, "\n"))
	case !found:
		t.Fatalf("waiting for %s: not seen in %v; the monitor reported:\n%s", what, wait, strings.Join(seen, "\n"))
	}
}

// lineWithin reads lines until one matches (found), within passes, or
// lines ends; seen are the lines read that didn't match.
func lineWithin(lines <-chan string, match func(string) bool, within time.Duration) (found bool, seen []string, ended bool) {
	timeout := time.NewTimer(within)
	defer timeout.Stop()
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				return false, seen, true
			}
			if match(l) {
				return true, seen, false
			}
			seen = append(seen, l)
		case <-timeout.C:
			return false, seen, false
		}
	}
}

// overlayInterface is netcfg's configurator as the engine's interface
// port (the agent's adapter, which this package can't import).
type overlayInterface struct{ c netcfg.Configurator }

func (o overlayInterface) Apply(ctx context.Context, c dataplane.InterfaceConfig) error {
	ifc := netcfg.Interface{Name: c.Name, Addrs: c.Addrs, MTU: c.MTU, Up: c.Up}
	return o.c.Apply(ctx, netcfg.Config{Interfaces: []netcfg.Interface{ifc}})
}

func (o overlayInterface) Close() error { return o.c.Close() }

// labNode is a node of the space running in its own network namespace:
// a real TUN there, configured by netcfg, under an engine whose links are
// real udp sockets on the lab node's loopback.
type labNode struct {
	*node
	ns string
}

func (nd *labNode) start(t *testing.T, reg *transport.Registry, tr *udp.Transport, listenOn string) {
	t.Helper()
	nsPath := "/run/netns/" + nd.ns
	dev, err := tun.CreateInNamespace(nsPath, tun.DefaultName, 1420)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := netcfg.NewInNamespace(nsPath, netcfg.OwnerOverlay)
	if err != nil {
		_ = dev.Close()
		t.Fatal(err)
	}
	e, err := dataplane.NewEngine(dataplane.EngineConfig{
		ID: nd.id, Space: testSpace, WireGuardKey: nd.key, Registry: reg, TUN: dev, Interface: overlayInterface{cfg}, Path: fastPaths,
		MTURaiseHold: labRaiseHold,
	})
	if err != nil {
		// Still the caller's.
		_ = cfg.Close()
		_ = dev.Close()
		t.Fatal(err)
	}
	nd.engine = e
	t.Cleanup(func() { _ = e.Close() })
	if listenOn != "" {
		l, err := tr.Listen(context.Background(), transport.ListenConfig{Address: listenOn}, transport.Admission{Peers: e.Inbound("udp")})
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan struct{})
		go func() {
			defer close(served)
			_ = e.Serve("udp", l)
		}()
		t.Cleanup(func() { _ = l.Close(); <-served })
	}
	if err := e.Apply(context.Background(), nd.section); err != nil {
		t.Fatal(err)
	}
}

func (nd *labNode) ping(t *testing.T, dst netip.Addr) {
	t.Helper()
	// The first pings wait for WireGuard's handshake.
	deadline := time.Now().Add(wait)
	for {
		out, err := inNamespace(nd.ns, "ping", "-c", "1", "-W", "1", dst.String())
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: ping %s: %v\n%s", nd.name, dst, err, out)
		}
	}
}

// startM0InNamespaces runs M0's three nodes in namespaces named after
// prefix, each on a real TUN, linked by udp over the lab node's loopbacks.
func startM0InNamespaces(t *testing.T, prefix string) (*labNode, *labNode, *labNode) {
	t.Helper()
	tr := udp.New(udp.Options{})
	reg, err := transport.NewRegistry(tr)
	if err != nil {
		t.Fatal(err)
	}
	// server-1 listens on both loopbacks: device-a dials it over IPv4,
	// device-b over IPv6.
	ports := make([]netip.AddrPort, 2)
	for i, a := range []string{"127.0.0.1:0", "[::1]:0"} {
		pc, err := net.ListenPacket("udp", a)
		if err != nil {
			t.Fatal(err)
		}
		ports[i] = pc.LocalAddr().(*net.UDPAddr).AddrPort()
		_ = pc.Close()
	}
	a, s, b := m0()
	s.section.Node.Listeners = []netmap.Listener{{Transport: "udp", Address: ports[0]}, {Transport: "udp", Address: ports[1]}}
	for i, dev := range []*node{a, b} {
		cred := make([]byte, udp.MinSecretSize)
		_, _ = rand.Read(cred)
		dev.section.Links = []netmap.Link{{Peer: s.id, Endpoints: []netmap.Endpoint{{Transport: "udp", Address: ports[i], Credential: cred}}}}
		s.section.Inbound[i] = netmap.InboundLink{Peer: dev.id, Transport: "udp", Credential: cred}
	}

	nodes := map[*node]*labNode{}
	for _, nd := range []*node{s, a, b} {
		nodes[nd] = &labNode{node: nd, ns: namespace(t, prefix+"-"+strings.TrimPrefix(nd.name, "device-"))}
	}
	nodes[s].start(t, reg, tr, ports[0].String())
	l6, err := tr.Listen(context.Background(), transport.ListenConfig{Address: ports[1].String()}, transport.Admission{Peers: nodes[s].engine.Inbound("udp")})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = nodes[s].engine.Serve("udp", l6) }()
	t.Cleanup(func() { _ = l6.Close() })
	nodes[a].start(t, reg, tr, "")
	nodes[b].start(t, reg, tr, "")
	return nodes[a], nodes[s], nodes[b]
}

// Two nodes in separate namespaces ping each other over overlay IPv4 and
// IPv6, directly and through a third as relay, with the kernel's own ping:
// TUN, router, WireGuard, path layer and udp, as in M0's acceptance.
func TestNamespacesPingOverTheOverlay(t *testing.T) {
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab")
	}
	la, ls, lb := startM0InNamespaces(t, "tp008")
	a, s, b := la.node, ls.node, lb.node
	nodes := map[*node]*labNode{a: la, s: ls, b: lb}

	for _, nd := range []*labNode{nodes[a], nodes[s], nodes[b]} {
		out, err := inNamespace(nd.ns, "ip", "-o", "addr", "show", "dev", tun.DefaultName)
		if err != nil || !strings.Contains(string(out), nd.v4.String()+"/16") || !strings.Contains(string(out), nd.v6.String()+"/48") {
			t.Fatalf("%s: TUN addresses: %v\n%s", nd.name, err, out)
		}
		if out, err := inNamespace(nd.ns, "ip", "-o", "link", "show", "dev", tun.DefaultName); err != nil || !strings.Contains(string(out), "mtu 1280") {
			t.Fatalf("%s: TUN link, want MTU 1280: %v\n%s", nd.name, err, out)
		}
	}

	for _, pair := range [][2]*node{{a, s}, {s, b}, {a, b}, {b, a}} {
		from := nodes[pair[0]]
		from.ping(t, pair[1].v4)
		from.ping(t, pair[1].v6)
	}
	if st := nodes[a].engine.Status(); len(st.Peers) != 2 || st.Peers[1].FirstHop != s.id {
		t.Fatalf("device-a's peers %+v, want device-b through server-1", st.Peers)
	}
	if c := nodes[s].engine.Status().Path; c.Forwarded == 0 {
		t.Fatalf("server-1 relayed nothing: %+v", c)
	}

	// Links shaped down to less than IPv6's minimum turn IPv6 off on
	// device-a, and back on when the shaping goes: the Apply lowers the
	// MTU at once, and the links' follower raises it again once the raise
	// hold has passed. Linux drops an interface's IPv6 addresses below
	// 1280; the re-apply puts them back.
	shaped, err := transport.Shaping{Padding: transporttest.Buckets(1000, 8000)}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	unshaped := a.section.Links[0].Endpoints[0]
	a.section.Links[0].Endpoints[0].Shaping = shaped
	if err := nodes[a].engine.Apply(context.Background(), a.section); err != nil {
		t.Fatal(err)
	}
	if st := nodes[a].engine.Status(); st.IPv6 || st.MTU != 1000-74-26-32 {
		t.Fatalf("shaped: status %+v, want IPv4 only", st)
	}
	if out, err := inNamespace(nodes[a].ns, "ip", "-o", "addr", "show", "dev", tun.DefaultName); err != nil || strings.Contains(string(out), a.v6.String()) || !strings.Contains(string(out), a.v4.String()) {
		t.Fatalf("shaped: TUN addresses %v\n%s", err, out)
	}
	nodes[a].ping(t, b.v4)
	if out, err := inNamespace(nodes[a].ns, "ping", "-c", "1", "-W", "1", b.v6.String()); err == nil {
		t.Fatalf("IPv6 ping crossed an IPv4-only overlay:\n%s", out)
	}
	events := addressEvents(t, nodes[a].ns)
	a.section.Links[0].Endpoints[0] = unshaped
	if err := nodes[a].engine.Apply(context.Background(), a.section); err != nil {
		t.Fatal(err)
	}
	waitForLine(t, events, func(l string) bool {
		return !strings.HasPrefix(l, "Deleted ") && strings.Contains(l, a.v6.String()+"/48")
	}, "device-a's IPv6 address coming back")
	if st := nodes[a].engine.Status(); !st.IPv6 || st.MTU != 1280 {
		t.Fatalf("unshaped: status %+v, want MTU 1280 with IPv6", st)
	}
	nodes[a].ping(t, b.v6)
	nodes[b].ping(t, a.v6)

	// Closing an engine takes its interface with it.
	if err := nodes[b].engine.Close(); err != nil {
		t.Fatal(err)
	}
	if out, err := inNamespace(nodes[b].ns, "ip", "link", "show", "dev", tun.DefaultName); err == nil {
		t.Fatalf("device-b's TUN outlived its engine:\n%s", out)
	}
}

// A TUN whose link goes down loses its IPv6 addresses, and its MTU may be
// changed meanwhile; once the link is up again the engine puts the
// interface back without a new map, and pings over IPv4 and IPv6 recover.
func TestTheOverlayComesBackAfterALinkBounce(t *testing.T) {
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab")
	}
	a, s, b := startM0InNamespaces(t, "tp059")
	a.ping(t, s.v4)
	a.ping(t, b.v6)
	addrs := func() string {
		out, err := inNamespace(a.ns, "ip", "-o", "addr", "show", "dev", tun.DefaultName)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return string(out)
	}
	link := func() string {
		out, err := inNamespace(a.ns, "ip", "-o", "link", "show", "dev", tun.DefaultName)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return string(out)
	}
	ipLink := func(args ...string) {
		t.Helper()
		if out, err := inNamespace(a.ns, append([]string{"ip", "link", "set", "dev", tun.DefaultName}, args...)...); err != nil {
			t.Fatalf("ip link set %v: %v\n%s", args, err, out)
		}
	}

	// The kernel's removal of the address is the event to wait for, not
	// its absence: a re-apply already under way when the link goes down
	// (a link event from the setup, at most one per cooldown) may put it
	// back on the down link right after.
	events := addressEvents(t, a.ns)
	ipLink("down")
	waitForLine(t, events, func(l string) bool {
		return strings.HasPrefix(l, "Deleted ") && strings.Contains(l, " "+tun.DefaultName+" ") && strings.Contains(l, a.v6.String()+"/48")
	}, "the TUN losing "+a.v6.String()+" going down")
	ipLink("mtu", "1400")
	ipLink("up")
	// Wait for both: a re-apply already pending when the link went down may
	// put the address back before the MTU was changed, and the one that
	// fixes the MTU comes only after the re-apply cooldown.
	back := func() bool {
		return strings.Contains(addrs(), a.v6.String()+"/48") && strings.Contains(link(), "mtu 1280")
	}
	for !back() {
		waitForLine(t, events, func(string) bool { return true }, "the TUN back with its IPv6 address and MTU 1280")
	}
	a.ping(t, s.v4)
	a.ping(t, s.v6)
	a.ping(t, b.v4)
	a.ping(t, b.v6)
	if st := a.engine.Status(); st.InterfaceReapplies == 0 || st.LastApplyError != "" || !st.IPv6 {
		t.Fatalf("status after the bounce: %+v", st)
	}
}
