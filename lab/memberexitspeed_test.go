//go:build lab

package lab_test

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestAMembersExitThroughput: device-b's traffic goes over a p2p link to device-a, a member's
// machine, and out there.
func TestAMembersExitThroughput(t *testing.T) {
	l := lab.Start(t, lab.Standard().Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1, lab.Internet).
		WithCleanLinks("it says how fast the exit itself is"))
	router, exit, b, server, inet := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.DeviceB), l.Node(lab.Server1), l.Node(lab.Internet)
	const second = "203.0.113.7"
	inet.MustExec(t, "ip", "addr", "add", second+"/32", "dev", "lo")
	router.MustExec(t, "ip", "route", "add", second+"/32", "via", inet.IPv4(lab.NetServers).String())
	server.MustExec(t, "ip", "route", "add", second+"/32", "via", inet.IPv4(lab.NetServers).String())
	space := newM0Space(t, router, server)
	space.spec = "/tmp/m0/spec.yaml"
	router.WriteFile(t, space.spec, fmt.Appendf(nil, `space: {name: home, ipv4: 100.64.0.0/10}
nodes:
  - {name: device-a, ingress: true, egress: true}
  - {name: device-b}
  - name: server-1
    lan: false
    tunnel: false
    endpoints: ["udp://%s:4500"]
    ingress: true
    relay: true
    egress: true
paths:
  - [device-a, server-1]
  - [device-b, server-1]
  - [device-b, device-a]
  - [device-b, server-1, device-a]
links:
  - {between: [device-a, device-b], transports: [p2p]}
rules:
  - cidr:%s/32 -> chain:server
  - default -> chain:home
chains:
  - {name: server, exit_node: server-1}
  - {name: home, exit_node: device-a}
`, server.IPv4(lab.NetServers), second))
	envelope, version := space.build(t)
	nodes := []*lab.Node{server, exit, b}
	for _, n := range nodes {
		space.install(t, n, n.Name, envelope)
	}
	far := inet.IPv4(lab.NetServers)
	configure(t, exit, `{"ingress": {}}`, egressTo(netip.PrefixFrom(far, 24).Masked()))
	for _, n := range nodes {
		startUp(t, n)
	}
	inet.Start(t, "iperf3", "-s")
	waitListeners(t, inet, 5201, 1)
	for _, n := range nodes[1:] {
		waitStatusFor(t, n, 2*time.Minute, nil, mapApplied(version))
	}
	exit.Start(t, "iperf3", "-s", "-p", "5202")
	run := func(what string, args ...string) {
		t.Helper()
		res, err := execResult(b, 60*time.Second, append([]string{"iperf3", "-t", "8", "-O", "1", "-J"}, args...)...)
		var ip struct {
			End struct {
				Sent struct{ Retransmits int }         `json:"sum_sent"`
				Got  struct{ Bits_per_second float64 } `json:"sum_received"`
			}
		}
		if err != nil || json.Unmarshal([]byte(res.Stdout), &ip) != nil {
			t.Errorf("%s: %v\n%s", what, err, res.Stdout)
			return
		}
		t.Logf("%s: %.0f Mbit/s, %d retransmits", what, ip.End.Got.Bits_per_second/1e6, ip.End.Sent.Retransmits)
	}
	lab.Eventually(t, 90*time.Second, func() error {
		_, err := execResult(b, 20*time.Second, "iperf3", "-c", far.String(), "-n", "1M")
		return err
	})
	lab.Eventually(t, 90*time.Second, func() error {
		_, _ = execResult(b, 20*time.Second, "iperf3", "-c", far.String(), "-n", "1M")
		st, err := readStatus(b, pollTimeout)
		if err != nil {
			return err
		}
		return activeLink("p2p")(st)
	})
	times := func(n *lab.Node) string {
		return n.MustExec(t, "sh", "-c", `for p in $(pgrep thinkpol); do echo "$(tr '\0' ' ' </proc/$p/cmdline | cut -c1-20) $(cut -d' ' -f14,15 /proc/$p/stat)"; done`)
	}
	own, _ := space.overlay(1)
	run("the link alone, up", "-c", own.String(), "-p", "5202")
	run("the link alone, down", "-c", own.String(), "-p", "5202", "-R")
	run("the server's exit, one up", "-c", second)
	run("the server's exit, one down", "-c", second, "-R")
	t.Log(times(exit), times(b))
	run("one connection up", "-c", far.String())
	t.Log(times(exit), times(b))
	run("one connection down", "-c", far.String(), "-R")
	t.Log(times(exit), times(b))
	t.Log(exit.MustExec(t, "sh", "-c", "ps -eo pid,user,time,args | grep thinkpol; thinkpol status | grep -i uplink"))
}
