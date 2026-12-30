//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestAMemberPicksTheExitAndTheTransports runs lab/maps/choices.yaml: a site sees
// the picked exit's address as soon as the call is back, a server is dialed over the
// picked transport and no other, or not at all, and one kept as a fallback can't be
// picked but takes over.
func TestAMemberPicksTheExitAndTheTransports(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, lab.Upstream().With(server(serverExit2), server(serverExit1)).
		Only(lab.Router, lab.DeviceA, serverExit2, serverExit1, lab.Internet, lab.Camouflage))
	router, dev, inet := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Internet)
	addr := func(name string) netip.Addr { return l.Node(name).IPv4(lab.NetServers) }

	space := &m0Space{builder: inet, spec: "/src/lab/maps/choices.yaml", env: []string{
		"EXIT2_IPV4=" + addr(serverExit2).String(), "EXIT1_IPV4=" + addr(serverExit1).String(),
		"CAMOUFLAGE_IPV4=" + lab.StartCamouflage(t, l)[0].Addr().String(),
	}}
	inet.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys server-exit2 server-exit1 server-exit3 device-a >/dev/null`)
	envelope, version := space.build(t)
	for _, name := range []string{serverExit2, serverExit1} {
		n := l.Node(name)
		space.install(t, n, name, envelope)
		configure(t, n, egressTo(netip.PrefixFrom(addr(name), 24).Masked()))
		startUp(t, n)
	}
	space.install(t, dev, lab.DeviceA, envelope)
	startUp(t, dev)
	st := waitStatus(t, dev, mapApplied(version), reach(2, 2))
	if offered := fmt.Sprint(st.Exits); offered != "[{exit2} {exit1}]" || st.Exit != "exit2" {
		t.Errorf("exits %s, in use %q, want exit2 and exit1, on exit2", offered, st.Exit)
	}

	inet.Start(t, "socat", "TCP-LISTEN:5001,reuseaddr,fork", "SYSTEM:echo $SOCAT_PEERADDR")
	waitListeners(t, inet, 5001, 1)
	seenAt := func(exit string) error {
		out, err := execRead(dev, 30*time.Second, "socat", "-u", "TCP:"+addr(lab.Internet).String()+":5001,connect-timeout=20", "-")
		if got := strings.TrimSpace(out); err != nil || got != addr(exit).String() {
			return fmt.Errorf("the site saw %q, want %s's %s: %v", got, exit, addr(exit), err)
		}
		return nil
	}
	leavesAt := func(exit string) {
		t.Helper()
		if err := seenAt(exit); err != nil {
			t.Error(err)
		}
	}
	refused := func(code int, args ...string) {
		t.Helper()
		if res, err := cli(t, dev, as("", "", args...)); err == nil || res.ExitCode != code {
			t.Errorf("thinkpol %v: %v, want exit code %d\n%s%s", args, err, code, res.Stdout, res.Stderr)
		}
	}
	linkOver := func(server, transport string) statusCheck {
		return func(st nodeStatus) error {
			id := ""
			for _, r := range st.EntryNodes {
				if r.Name == server {
					id = r.NodeID
				}
			}
			for _, n := range st.DataPlane.Neighbors {
				if n.NodeID == id && slices.ContainsFunc(n.Links, func(l linkStatus) bool { return l.Active && l.Up && l.Transport == transport }) {
					return nil
				}
			}
			return fmt.Errorf("no active %s link to %s", transport, server)
		}
	}
	// A link is found dead sooner under traffic.
	dev.Start(t, "ping", "-i", "0.2", addr(lab.Internet).String())
	// cut runs during while the router drops what goes to and from a server's port.
	cut := func(server, port string, during func()) {
		t.Helper()
		proto, number, _ := strings.Cut(port, " ")
		router.MustExec(t, "sh", "-ec", fmt.Sprintf(`nft add table inet choices
nft add chain inet choices cut '{ type filter hook forward priority 0; }'
nft add rule inet choices cut ip daddr %[1]s %[2]s dport %[3]s drop
nft add rule inet choices cut ip saddr %[1]s %[2]s sport %[3]s drop`, addr(server), proto, number))
		during()
		router.MustExec(t, "nft", "delete", "table", "inet", "choices")
	}

	lab.Eventually(t, 60*time.Second, func() error { return seenAt(serverExit2) })
	dev.MustExec(t, "thinkpol", "exit", "exit1")
	leavesAt(serverExit1)
	refused(64, "exit", "exit3")
	leavesAt(serverExit1)
	dev.MustExec(t, "thinkpol", "exit", "-auto")
	leavesAt(serverExit2)

	// sent is what the router saw go to server-exit2 since the last call, but for
	// ICMP: the kernel's answer when the server's packets meet a closed port.
	sent := func() (udpDials, tcp, all int) {
		t.Helper()
		out := router.MustExec(t, "sh", "-ec", fmt.Sprintf(`nft list table inet seen 2>/dev/null || true
nft delete table inet seen 2>/dev/null || true
nft -f - <<'EOF'
table inet seen {
	set dials { type inet_service; flags dynamic; size 1024; }
	chain seen {
		type filter hook forward priority -1;
		ip daddr %[1]s meta l4proto != icmp counter
		ip daddr %[1]s tcp dport 443 counter
		ip daddr %[1]s udp dport 4500 add @dials { udp sport }
	}
}
EOF`, addr(serverExit2)))
		_, dials, _ := strings.Cut(out, "elements = {")
		dials, _, _ = strings.Cut(dials, "}")
		var packets [2]int
		for i, m := range regexp.MustCompile(`counter packets (\d+)`).FindAllStringSubmatch(out, 2) {
			packets[i], _ = strconv.Atoi(m[1])
		}
		return len(regexp.MustCompile(`\d+`).FindAllString(dials, -1)), packets[1], packets[0]
	}

	waitStatus(t, dev, linkOver(serverExit2, "reality"))
	dev.MustExec(t, "thinkpol", "transport", serverExit2, "udp")
	waitStatusFor(t, dev, backBound, nil, linkOver(serverExit2, "udp"))
	leavesAt(serverExit2)
	cut(serverExit2, "udp 4500", func() {
		waitStatusFor(t, dev, deadBound, nil, reach(1, 2))
		sent()
		dials := 0
		lab.Eventually(t, 90*time.Second, func() error {
			udp, tcp, _ := sent()
			if dials += udp; tcp > 0 {
				t.Fatalf("%d packets to reality's port, which wasn't picked", tcp)
			}
			if dials < 3 {
				return fmt.Errorf("%d dials over udp", dials)
			}
			return nil
		})
		waitStatus(t, dev, reach(1, 2))
	})
	waitStatusFor(t, dev, backBound, nil, linkOver(serverExit2, "udp"))

	dev.MustExec(t, "thinkpol", "transport", serverExit2, "off")
	waitStatus(t, dev, reach(1, 1), health("down", "exit_node_no_handshake"))
	dev.MustExec(t, "thinkpol", "exit", "exit1")
	leavesAt(serverExit1)
	// A start dials every server at once.
	dev.MustExec(t, "thinkpol", "disconnect")
	sent()
	dev.MustExec(t, "thinkpol", "connect")
	waitStatus(t, dev, linkOver(serverExit1, "reality"), reach(1, 1))
	leavesAt(serverExit1)
	if _, _, all := sent(); all > 0 {
		t.Errorf("%d packets to a server that is off", all)
	}

	refused(1, "transport", serverExit1, "udp")
	waitStatus(t, dev, linkOver(serverExit1, "reality"))
	cut(serverExit1, "tcp 443", func() {
		waitStatusFor(t, dev, deadBound, nil, linkOver(serverExit1, "udp"))
		leavesAt(serverExit1)
	})
	waitStatusFor(t, dev, backBound, nil, linkOver(serverExit1, "reality"))

	dev.MustExec(t, "thinkpol", "transport", serverExit1, "off")
	waitStatus(t, dev, tunnelStopped)
	dev.MustExec(t, "thinkpol", "connect")
	waitStatus(t, dev, linkOver(serverExit1, "reality"), reach(1, 1))
}
