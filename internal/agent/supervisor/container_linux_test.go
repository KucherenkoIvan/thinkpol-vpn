//go:build linux && !android

package supervisor_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vishvananda/netlink"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/egress"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// containerOptions are options in container mode, the uplink lo so the
// table has one to name, with a container's sysctls as the run line sets
// them.
func containerOptions(env []string) (supervisor.Options, supervisor.ContainerSysctls) {
	o := options(env)
	o.Isolation = supervisor.IsolationContainer
	o.Uplink = func() (egress.Uplink, error) { return egress.Uplink{Name: "lo", IPv4: true}, nil }
	return supervisor.WithContainerSysctls(o)
}

// TestContainerWorkerHasNoNamespaces: in container mode the worker runs in
// the supervisor's own namespaces, as the slot's unprivileged user with no
// supplementary groups, no_new_privs and only the network capabilities;
// there is no veth, a second space is refused, and the container's table
// confines the space until Close removes it.
func TestContainerWorkerHasNoNamespaces(t *testing.T) {
	needsLab(t)
	a := netmap.NewSpaceID()
	opts, sys := containerOptions([]string{envProbe + "=1"})
	s, err := supervisor.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = s.Close()
		}
	})
	sp := spacesOf(a)
	sp[0].Egress = supervisor.EgressGrant{IPv4: true}
	sp[0].Dials = []supervisor.Dial{{Address: netip.MustParseAddrPort("192.0.2.7:443"), Network: "tcp"}}
	if err := s.SetSpaces(sp); err != nil {
		t.Fatal(err)
	}
	w := waitReady(t, s, a)[0]
	v, lines := probeDone(t, s, a)
	if w.Link != "" || len(spaceLinks(t)) != 0 {
		t.Errorf("a veth in container mode: link %q, links %v", w.Link, spaceLinks(t))
	}
	if w.UID != supervisor.DefaultUIDBase {
		t.Errorf("worker uid %d, want %d", w.UID, supervisor.DefaultUIDBase)
	}
	st := status(t, w.PID)
	for _, k := range []string{"Uid", "Gid"} {
		want := strings.Repeat(strconv.Itoa(int(w.UID))+"\t", 4)
		if st[k]+"\t" != want {
			t.Errorf("worker %s %q, want %d throughout", k, st[k], w.UID)
		}
	}
	if g := strings.TrimSpace(st["Groups"]); g != "" || st["NoNewPrivs"] != "1" {
		t.Errorf("worker groups %q, NoNewPrivs %q", g, st["NoNewPrivs"])
	}
	for _, k := range []string{"CapEff", "CapPrm"} {
		if got, _ := strconv.ParseUint(st[k], 16, 64); got != capsKept {
			t.Errorf("worker %s %s, want %016x", k, st[k], capsKept)
		}
	}
	if st["CapInh"] != "0000000000000000" || st["CapAmb"] != "0000000000000000" {
		t.Errorf("worker CapInh %s CapAmb %s", st["CapInh"], st["CapAmb"])
	}
	// Another user's /proc/<pid>/ns is closed without SYS_PTRACE: what the
	// worker sees shows its namespaces are the supervisor's (its links,
	// its root), and its status a PID namespace of none of its own.
	var links []string
	if ls, err := dump(netlink.LinkList); err == nil {
		for _, l := range ls {
			links = append(links, l.Attrs().Name)
		}
	}
	slices.Sort(links)
	if v["links"] != strings.Join(links, ",") || v["root"] != dirList("/") {
		t.Errorf("the worker sees links %q and root %q, the supervisor %q and %q", v["links"], v["root"], strings.Join(links, ","), dirList("/"))
	}
	if nspid := strings.Fields(st["NSpid"]); len(nspid) != 1 {
		t.Errorf("worker NSpid %q: a PID namespace of its own", st["NSpid"])
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "can netadmin") || !strings.Contains(joined, "cannot mount") {
		t.Errorf("want NET_ADMIN and no mount: %q", lines)
	}

	table := nftTable(t)
	for _, want := range []string{
		"chain space_out", "chain worker_out", "meta iiftype 65534 goto space_out", fmt.Sprintf("skuid %d", w.UID),
		"169.254.0.0/16 counter packets 0 bytes 0 drop", `oifname "lo" meta nfproto ipv4 accept`,
		"ip daddr 192.0.2.7 tcp dport 443 accept", "meta mark set meta mark | 0x40000000", "meta mark & 0x40000000", "masquerade to :32768-60999",
		"chain input", "iiftype != 65534", `iifname != "lo"`, "pkttype host", "fib daddr . iif type != local",
	} {
		if !strings.Contains(table, want) {
			t.Errorf("the container's table has no %q:\n%s", want, table)
		}
	}
	if hasTable(t, supervisor.ArpTableName) {
		t.Error("an arp table in container mode")
	}

	b := netmap.NewSpaceID()
	if err := s.SetSpaces(spacesOf(a, b)); !errors.Is(err, supervisor.ErrOneSpace) {
		t.Fatalf("two spaces: %v, want ErrOneSpace", err)
	}
	if w2, ok := info(s, a); !ok || w2.PID != w.PID || !alive(w.PID) {
		t.Errorf("the refusal touched the served space: %+v", w2)
	}

	closed = true
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if hasTable(t, supervisor.TableName) {
		t.Error("the container's table outlived Close")
	}
	if alive(w.PID) {
		t.Error("the worker outlived Close")
	}
	if written := sys.Written(); len(written) != 0 {
		t.Errorf("container mode wrote sysctls: %v", written)
	}
}

// TestContainerModeRefusesToStartOnAHost: where /proc/sys/net is writable
// (the lab's node, as a host or a privileged container) container mode
// refuses at New, before it touches anything: no table, no lock held.
func TestContainerModeRefusesToStartOnAHost(t *testing.T) {
	needsLab(t)
	o := options(nil)
	o.Isolation = supervisor.IsolationContainer
	s, err := supervisor.New(o)
	if err == nil {
		_ = s.Close()
		t.Fatal("container mode started where /proc/sys/net is writable")
	}
	if !strings.Contains(err.Error(), "/proc/sys/net is writable") {
		t.Errorf("refused for %v, want the writable /proc/sys/net named", err)
	}
	if hasTable(t, supervisor.TableName) {
		t.Error("a refused start installed the table")
	}
	s, err = supervisor.New(options(nil))
	if err != nil {
		t.Fatalf("namespaces mode after the refusal: %v", err)
	}
	_ = s.Close()
}

// TestContainerRefusesAMapItCantForward: a map granting egress in a
// family the container doesn't forward is refused before it changes
// anything: the worker never gets its config, the table never its grant,
// and nothing is written.
func TestContainerRefusesAMapItCantForward(t *testing.T) {
	needsLab(t)
	a := netmap.NewSpaceID()
	opts, sys := containerOptions([]string{envProbe + "=1"})
	s, err := supervisor.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.SetSpaces([]supervisor.Space{{ID: a, Config: []byte("served")}}); err != nil {
		t.Fatal(err)
	}
	waitReady(t, s, a)
	awaitConfigHash(t, s, a, []byte("served"))

	// Only something outside the container could turn it off; the start
	// checked it.
	sys.Set("net/ipv4/ip_forward", "0")
	refused := []byte("refused")
	err = s.SetSpaces([]supervisor.Space{{ID: a, Config: refused, Egress: supervisor.EgressGrant{IPv4: true}}})
	if err == nil || !strings.Contains(err.Error(), "--sysctl net.ipv4.ip_forward=1") {
		t.Fatalf("a map needing IPv4 forwarding the container lacks: %v", err)
	}
	if table := nftTable(t); strings.Contains(table, "nfproto ipv4 accept") {
		t.Errorf("the refused grant reached the table:\n%s", table)
	}
	// Configs arrive in order: the next one comes, the refused one never.
	later := []byte("later")
	if err := s.SetSpaces([]supervisor.Space{{ID: a, Config: later}}); err != nil {
		t.Fatal(err)
	}
	awaitConfigHash(t, s, a, later)
	refusedLine := fmt.Sprintf("config sha256=%x", sha256.Sum256(refused))
	for _, l := range probeLines(s, a) {
		if strings.HasPrefix(l, refusedLine) {
			t.Errorf("the worker got the refused map's config: %q", l)
		}
	}
	if written := sys.Written(); len(written) != 0 {
		t.Errorf("container mode wrote sysctls: %v", written)
	}
}

// TestContainerTableKeepsNeighboursOffOverlayAddresses: a packet that
// comes in on one of the container's interfaces (a neighbour on its
// Docker network) for an address on another (the worker's TUN, an
// overlay address) is dropped; one for the interface's own address
// arrives.
func TestContainerTableKeepsNeighboursOffOverlayAddresses(t *testing.T) {
	needsLab(t)
	opts, _ := containerOptions(nil)
	s, err := supervisor.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	peer := "tpt-peer-" + strconv.Itoa(os.Getpid())
	ip := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
			t.Fatalf("ip %v: %v: %s", args, err, out)
		}
	}
	ip("netns", "add", peer)
	t.Cleanup(func() { _ = exec.Command("ip", "netns", "del", peer).Run() })
	ip("tuntap", "add", "dev", "tpt-tun0", "mode", "tun")
	t.Cleanup(func() { _ = exec.Command("ip", "link", "del", "tpt-tun0").Run() })
	ip("addr", "add", "100.64.0.9/32", "dev", "tpt-tun0")
	ip("link", "set", "tpt-tun0", "up")
	ip("link", "add", "tpt-a", "type", "veth", "peer", "name", "tpt-b", "netns", peer)
	t.Cleanup(func() { _ = exec.Command("ip", "link", "del", "tpt-a").Run() })
	ip("addr", "add", "192.0.2.1/30", "dev", "tpt-a")
	ip("link", "set", "tpt-a", "up")
	ip("-n", peer, "addr", "add", "192.0.2.2/30", "dev", "tpt-b")
	ip("-n", peer, "link", "set", "tpt-b", "up")
	ip("-n", peer, "route", "add", "100.64.0.9/32", "via", "192.0.2.1")

	overlay, own := netip.MustParseAddr("100.64.0.9"), netip.MustParseAddr("192.0.2.1")
	got := map[netip.Addr]chan string{}
	for _, a := range []netip.Addr{overlay, own} {
		pc, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(a, 9101)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pc.Close() })
		ch := make(chan string, 8)
		got[a] = ch
		go func() {
			buf := make([]byte, 64)
			for {
				n, err := pc.Read(buf)
				if err != nil {
					return
				}
				ch <- string(buf[:n])
			}
		}()
	}
	send := func(to netip.Addr) {
		cmd := exec.Command("ip", "netns", "exec", peer, "nc", "-u", "-w1", to.String(), "9101")
		cmd.Stdin = strings.NewReader("from a neighbour\n")
		_ = cmd.Run()
	}
	send(overlay)
	send(own)
	await := func(a netip.Addr) string {
		t.Helper()
		select {
		case m := <-got[a]:
			return m
		case <-time.After(10 * time.Second):
			t.Fatalf("nothing arrived at %s", a)
			return ""
		}
	}
	await(own)
	// What the neighbour sent to the overlay address first would be ahead of
	// the node's own.
	c, err := net.Dial("udp", net.JoinHostPort(overlay.String(), "9101"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write([]byte("from the node")); err != nil {
		t.Fatal(err)
	}
	if m := await(overlay); m != "from the node" {
		t.Fatalf("a neighbour reached the overlay address: %q", m)
	}
}

// TestContainerSpaceGrantsShapeTheTable: the families a space may egress
// in follow its grant, and a family granted that the uplink doesn't carry
// is refused with "no route".
func TestContainerSpaceGrantsShapeTheTable(t *testing.T) {
	needsLab(t)
	a := netmap.NewSpaceID()
	opts, _ := containerOptions(nil)
	s, err := supervisor.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	sp := spacesOf(a)
	sp[0].Egress = supervisor.EgressGrant{IPv4: true, IPv6: true}
	if err := s.SetSpaces(sp); err != nil {
		t.Fatal(err)
	}
	waitReady(t, s, a)
	table := nftTable(t)
	if !strings.Contains(table, `oifname "lo" meta nfproto ipv4 accept`) || !strings.Contains(table, "meta nfproto ipv6 counter packets 0 bytes 0 reject with icmpx no-route") {
		t.Errorf("IPv4 egress, IPv6 refused (the uplink carries no IPv6) wanted:\n%s", table)
	}
	sp[0].Egress = supervisor.EgressGrant{}
	if err := s.SetSpaces(sp); err != nil {
		t.Fatal(err)
	}
	if table := nftTable(t); strings.Contains(table, "nfproto ipv4 accept") || strings.Contains(table, "no-route") {
		t.Errorf("egress taken back, still in the table:\n%s", table)
	}
}

func nftTable(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("nft", "list", "table", "inet", supervisor.TableName).CombinedOutput()
	if err != nil {
		t.Fatalf("nft list table: %v: %s", err, out)
	}
	return string(out)
}
