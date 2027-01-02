//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestComputersInTwoHomesHearEachOther: device-a (mode lan) and device-b (mode tunnel, the local
// network allowed), each at a home of its own, have server-1 for a relay and device-b has it for
// an exit, and the space's broadcasts are on.
//
//   - A program of either hears the other's by each address that reaches everybody, sees its
//     address in the space and answers it there.
//   - The sender's home hears each packet once, from the sender's address there, and can
//     answer; not what is for the space's own address, and nothing of the other's.
//   - A phone of the space and what is behind the exit get none.
//   - A question for a name stays at home.
//   - Once the map says no more, nothing passes, while both run.
func TestComputersInTwoHomesHearEachOther(t *testing.T) {
	t.Parallel()
	const phone = "my-phone"
	l := lab.Start(t, lab.Topology{
		Networks: []lab.Network{{Name: lab.NetDevices}, {Name: netHome}, {Name: netHomeC}, {Name: lab.NetServers}},
		Nodes: []lab.NodeSpec{
			{Name: lab.Router, Networks: []string{lab.NetDevices, netHome, netHomeC, lab.NetServers}, Forward: true},
			{Name: lab.DeviceA, Networks: []string{lab.NetDevices}, Gateway: lab.Router},
			{Name: "neighbor", Networks: []string{lab.NetDevices}, Gateway: lab.Router},
			{Name: lab.DeviceB, Networks: []string{netHome}, Gateway: lab.Router},
			{Name: "neighbor-b", Networks: []string{netHome}, Gateway: lab.Router},
			{Name: phone, Networks: []string{netHomeC}, Gateway: lab.Router},
			{Name: lab.Server1, Networks: []string{lab.NetServers}, Gateway: lab.Router, Forward: true},
			{Name: lab.Internet, Networks: []string{lab.NetServers}, Gateway: lab.Router},
		},
	})
	server, inet, mobile := l.Node(lab.Server1), l.Node(lab.Internet), l.Node(phone)
	space := newM0Space(t, inet, server)
	space.spec = "/tmp/m0/spec.yaml"
	inet.MustExec(t, "sh", "-ec", "cd /tmp/m0 && thinkpol keygen -out keys "+phone+" >/dev/null")
	write := func(broadcasts bool) ([]byte, string) {
		inet.WriteFile(t, space.spec, fmt.Appendf(nil, `space: {ipv4: 100.64.0.0/24, broadcasts: %v}
nodes:
  - {name: server-1, lan: false, tunnel: false, endpoints: ["udp://%s:4500"], ingress: true, relay: true, egress: true}
  - {name: device-a}
  - {name: device-b}
  - {name: my-phone}
paths:
  - [device-a, server-1]
  - [device-b, server-1]
  - [my-phone, server-1]
  - [device-a, server-1, device-b]
  - [device-a, server-1, my-phone]
  - [device-b, server-1, my-phone]
chains:
  - {name: out, exit_node: server-1}
rules:
  - default -> chain:out
`, broadcasts, server.IPv4(lab.NetServers)))
		return space.build(t)
	}
	envelope, version := write(true)

	homes := []*broadcastHome{
		{Node: l.Node(lab.DeviceA), neighbor: l.Node("neighbor"), network: lab.NetDevices},
		{Node: l.Node(lab.DeviceB), neighbor: l.Node("neighbor-b"), network: netHome},
	}
	space.install(t, server, lab.Server1, envelope)
	configure(t, server, egressTo(netip.PrefixFrom(server.IPv4(lab.NetServers), 24).Masked()))
	startUp(t, server)
	for _, n := range []*lab.Node{homes[0].Node, homes[1].Node, mobile} {
		space.install(t, n, n.Name, envelope)
	}
	configure(t, homes[0].Node, `{"mode": "lan"}`)
	configure(t, homes[1].Node, `{"defaults": {"kill_switch": true, "allow_local_network": true}}`)
	for _, n := range []*lab.Node{homes[0].Node, homes[1].Node, mobile} {
		startUp(t, n)
	}
	for _, n := range []*lab.Node{homes[0].Node, homes[1].Node, mobile} {
		waitStatus(t, n, mapApplied(version), linkUp)
	}
	for i, h := range homes {
		h.v4, h.v6 = space.overlay(byte(i + 2))
		h.sees = h.neighbor.Capture(t, "udp dst port 27015 or udp dst port 5353")
		for _, n := range []*lab.Node{h.Node, h.neighbor} {
			answersBroadcasts(t, n)
		}
	}
	waitStatus(t, homes[1].Node, routeTableEnforced, lanSubnets(
		netip.PrefixFrom(homes[1].IPv4(netHome), 24).Masked(), netip.PrefixFrom(homes[1].IPv6(netHome), 64).Masked()))
	reaches(t, homes[0].Node, homes[1].v4, time.Minute)
	elsewhere := []*lab.Capture{mobile.Capture(t, "udp port 27015"), inet.Capture(t, "udp port 27015")}

	const spaces, everybody, group, group6 = "100.64.0.255", "255.255.255.255", "239.1.2.3", "ff05::1234"
	for i, h := range homes {
		other := homes[1-i]
		for _, to := range []string{spaces, everybody, group, group6} {
			want := []string{other.Name + " hears " + h.v4.String()}
			if to == group6 {
				want = []string{other.Name + " hears [" + h.v6.StringExpanded() + "]"}
			}
			if to != spaces {
				from := h.IPv4(h.network).String()
				if to == group6 {
					from = "[fe80:"
				}
				want = append(want, h.neighbor.Name+" hears "+from)
			}
			h.asks(t, to, want...)
		}
		h.says(t, 5353, "\\0\\0\\0\\0", group)
	}
	for _, h := range homes {
		h.sees.WaitFor(t, 10*time.Second, func(p lab.Packet) bool { return p.DstPort == 5353 })
		seen := map[string]bool{}
		for _, p := range complete(t, h.sees) {
			if said := fmt.Sprint(p.Dst, string(p.Payload)); seen[said] {
				t.Errorf("%s: %v twice", h.neighbor.Name, p)
			} else {
				seen[said] = true
			}
			if p.Src != h.IPv4(h.network) && !p.Src.IsLinkLocalUnicast() || p.Dst.String() == spaces {
				t.Errorf("%s: %v, want only what %s sends from home", h.neighbor.Name, p, h.Name)
			}
		}
	}

	envelope, version = write(false)
	for _, h := range homes {
		putMap(t, h.Node, envelope)
		waitStatus(t, h.Node, mapApplied(version))
	}
	for i, h := range homes {
		reaches(t, h.Node, homes[1-i].v4, time.Minute)
		for _, to := range []string{spaces, everybody, group, group6} {
			if got := h.says(t, 27015, "off", to); strings.Contains(got, homes[1-i].Name) {
				t.Errorf("with broadcasts off %s's to %s: %q", h.Name, to, got)
			}
		}
	}
	for i, c := range elsewhere {
		if ps := complete(t, c); len(ps) > 0 {
			t.Errorf("%s got %d packets, the first %v", []string{phone, "behind the exit"}[i], len(ps), ps[0])
		}
	}
}

// broadcastHome is a computer and another machine beside it.
type broadcastHome struct {
	*lab.Node
	neighbor *lab.Node
	network  string
	v4, v6   netip.Addr // in the space
	sees     *lab.Capture
	said     int
}

// answersBroadcasts has programs on n that say whom they hear on port 27015. They name no
// interface, as most don't.
func answersBroadcasts(t *testing.T, n *lab.Node) {
	t.Helper()
	answer := `SYSTEM:echo "$(hostname) hears $SOCAT_PEERADDR"`
	n.Start(t, "socat", "UDP4-RECVFROM:27015,reuseaddr,fork,ip-add-membership=239.1.2.3:0.0.0.0", answer)
	n.Start(t, "socat", "UDP6-RECVFROM:27015,ipv6only=1,reuseaddr,fork,ipv6-join-group=[ff05::1234]:0", answer)
	lab.Eventually(t, 30*time.Second, func() error {
		out, err := execRead(n, pollTimeout, "ss", "-H", "-lnu", "sport = :27015")
		if err == nil && strings.Count(out, ":27015") < 2 {
			err = fmt.Errorf("%s listens on %q", n.Name, out)
		}
		return err
	})
}

// says sends one datagram, another one each time, and returns the answers of a second. The
// kill switch may refuse it.
func (h *broadcastHome) says(t *testing.T, port int, what, to string) string {
	t.Helper()
	h.said++
	target := fmt.Sprintf("UDP4-DATAGRAM:%s:%d,broadcast", to, port)
	if strings.Contains(to, ":") {
		target = fmt.Sprintf("UDP6-DATAGRAM:[%s]:%d", to, port)
	}
	return h.MustExec(t, "sh", "-c", fmt.Sprintf("printf '%s %s %d' | socat -t 1 - '%s' || true", what, h.Name, h.said, target))
}

// asks until each of want has answered: a packet may get lost.
func (h *broadcastHome) asks(t *testing.T, to string, want ...string) {
	t.Helper()
	lab.Eventually(t, 20*time.Second, func() error {
		got := h.says(t, 27015, "anyone?", to)
		for _, w := range want {
			if !strings.Contains(got, w) {
				return fmt.Errorf("%s asks %s: no %q in %q", h.Name, to, w, got)
			}
		}
		return nil
	})
}
