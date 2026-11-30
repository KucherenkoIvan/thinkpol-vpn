//go:build linux && !android

package supervisor_test

import (
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vishvananda/netlink"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/egress"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// containerOptions are options in container mode, the uplink lo so the
// table has one to name.
func containerOptions(env []string) supervisor.Options {
	o := options(env)
	o.Isolation = supervisor.IsolationContainer
	o.Uplink = func() (egress.Uplink, error) { return egress.Uplink{Name: "lo", IPv4: true}, nil }
	return o
}

// TestContainerWorkerHasNoNamespaces: in container mode the worker runs in
// the supervisor's own namespaces, as the slot's unprivileged user with no
// supplementary groups, no_new_privs and only the network capabilities;
// there is no veth, a second space is refused, and the container's table
// confines the space until Close removes it.
func TestContainerWorkerHasNoNamespaces(t *testing.T) {
	needsLab(t)
	a := netmap.NewSpaceID()
	opts := containerOptions([]string{envProbe + "=1"})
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
		"ip daddr 192.0.2.7 tcp dport 443 accept", "masquerade to :32768-60999",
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
}

// TestContainerSpaceGrantsShapeTheTable: the families a space may egress
// in follow its grant, and a family granted that the uplink doesn't carry
// is refused with "no route".
func TestContainerSpaceGrantsShapeTheTable(t *testing.T) {
	needsLab(t)
	a := netmap.NewSpaceID()
	s, err := supervisor.New(containerOptions(nil))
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
