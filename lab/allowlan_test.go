//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestAllowLANReachesTheLocalNetwork: everything goes to server-1, the exit,
// over a network that delays, loses and limits. With allow-LAN on, device-a
// reaches its own network directly, with the kill switch off and on; another
// private network answers through the tunnel alone, and a public subnet on the
// device's own link goes into it. On another network the device reaches that
// one, and the old one's subnet goes into the tunnel.
func TestAllowLANReachesTheLocalNetwork(t *testing.T) {
	t.Parallel()
	const cafe = "cafe"
	l := lab.Start(t, lab.Topology{
		Networks: []lab.Network{{Name: lab.NetDevices}, {Name: cafe}, {Name: lab.NetServers}},
		Nodes: []lab.NodeSpec{
			{Name: lab.Router, Networks: []string{lab.NetDevices, cafe, lab.NetServers}, Forward: true},
			{Name: lab.DeviceA, Networks: []string{lab.NetDevices, cafe}, Gateway: lab.Router},
			{Name: lab.Server1, Networks: []string{lab.NetServers}, Gateway: lab.Router, Forward: true},
			{Name: lab.Internet, Networks: []string{lab.NetServers}, Gateway: lab.Router},
		},
	})
	router, dev, server, internet := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Server1), l.Node(lab.Internet)
	for _, network := range []string{lab.NetDevices, cafe, lab.NetServers} {
		router.MustExec(t, "tc", "qdisc", "add", "dev", router.Interface(network), "root", "netem", "delay", "10ms", "loss", "0.5%", "rate", "20mbit")
	}
	dev.MustExec(t, "ip", "link", "set", dev.Interface(cafe), "down")
	dev.MustExec(t, "ip", "addr", "add", "203.0.113.50/24", "dev", dev.Interface(lab.NetDevices))
	const publicLAN = "203.0.113.9"

	space := newM0Space(t, internet, server)
	space.spec = "/tmp/m0/spec.yaml"
	internet.WriteFile(t, space.spec, fmt.Appendf(nil, `nodes:
  - {name: server-1, kind: server, endpoints: ["udp://%s:4500"], ingress: true, egress: true}
  - {name: device-a, kind: device}
paths:
  - [device-a, server-1]
chains:
  - {name: out, exit: server-1}
rules:
  - default -> chain:out
`, server.IPv4(lab.NetServers)))
	envelope, version := space.build(t)
	space.install(t, server, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)
	configure(t, server, egressTo(netip.PrefixFrom(server.IPv4(lab.NetServers), 24).Masked()))
	startUp(t, server)
	startUp(t, dev)
	waitStatus(t, dev, mapApplied(version), routeTableEnforced)

	// The router is a host on both of the device's networks; the exit may not
	// reach it there, so it answers only directly.
	hosts := func(network string) []netip.Addr {
		return []netip.Addr{router.IPv4(network), router.IPv6(network)}
	}
	goes := func(want string, dsts ...string) {
		t.Helper()
		for _, dst := range dsts {
			if got, err := routeDev(dev, execTimeout, dst); err != nil || got != want {
				t.Errorf("%s goes %s (%v), want %s", dst, got, err, want)
			}
		}
	}
	tunnelled := func(network string) {
		t.Helper()
		for _, a := range hosts(network) {
			goes("thinkpol0", a.String())
			noPing(t, dev, "-c", "2", "-W", "1", a.String())
		}
	}
	reaches := func(network string) {
		t.Helper()
		waitStatus(t, dev, lanSubnets(
			netip.PrefixFrom(dev.IPv4(network), 24).Masked(), netip.PrefixFrom(dev.IPv6(network), 64).Masked()))
		for _, a := range hosts(network) {
			goes("eth", a.String())
			ping(t, dev, a)
		}
		goes("thinkpol0", internet.IPv4(lab.NetServers).String(), internet.IPv6(lab.NetServers).String(), publicLAN)
		ping(t, dev, internet.IPv4(lab.NetServers))
	}

	tunnelled(lab.NetDevices)
	dev.MustExec(t, "thinkpol", "allow-lan", "on")
	reaches(lab.NetDevices)
	dev.MustExec(t, "thinkpol", "kill-switch", "on")
	reaches(lab.NetDevices)
	noPing(t, dev, "-c", "2", "-W", "1", "-I", dev.Interface(lab.NetDevices), internet.IPv4(lab.NetServers).String())

	dev.MustExec(t, "ip", "link", "set", dev.Interface(lab.NetDevices), "down")
	dev.MustExec(t, "ip", "link", "set", dev.Interface(cafe), "up")
	dev.MustExec(t, "ip", "addr", "add", dev.IPv6(cafe).String()+"/64", "dev", dev.Interface(cafe), "nodad")
	dev.MustExec(t, "ip", "route", "replace", "default", "via", router.IPv4(cafe).String())
	reaches(cafe)
	tunnelled(lab.NetDevices)
	noPing(t, dev, "-c", "2", "-W", "1", "-I", dev.Interface(cafe), router.IPv4(lab.NetDevices).String())

	dev.MustExec(t, "thinkpol", "allow-lan", "off")
	tunnelled(cafe)
}

// lanSubnets: allow-LAN sends exactly these direct.
func lanSubnets(want ...netip.Prefix) statusCheck {
	return func(st nodeStatus) error {
		if !slices.Equal(st.KillSwitch.LANSubnets, want) {
			return fmt.Errorf("allow-LAN's subnets %v, want %v", st.KillSwitch.LANSubnets, want)
		}
		return nil
	}
}
