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
paths:
  - [device-a, server-1]
  - [device-b, server-1]
  - [device-b, device-a]
  - [device-b, server-1, device-a]
links:
  - {between: [device-a, device-b], transports: [p2p]}
rules:
  - default -> chain:home
chains:
  - {name: home, exit_node: device-a}
`, server.IPv4(lab.NetServers)))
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
	own, _ := space.overlay(1)
	exit.Start(t, "iperf3", "-s", "-p", "5202")
	run := func(what string, args ...string) {
		t.Helper()
		res, err := execResult(b, 60*time.Second, append([]string{"iperf3", "-t", "8", "-O", "1", "-J"}, args...)...)
		var ip struct {
			End struct {
				Sent struct{ Retransmits int }          `json:"sum_sent"`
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
	run("the link alone, up", "-c", own.String(), "-p", "5202")
	run("the link alone, down", "-c", own.String(), "-p", "5202", "-R")
	run("one connection up", "-c", far.String())
	run("one connection down", "-c", far.String(), "-R")
	run("eight up", "-c", far.String(), "-P", "8")
	run("eight down", "-c", far.String(), "-P", "8", "-R")
	t.Log(exit.MustExec(t, "sh", "-c", "ps -eo pid,user,time,args | grep thinkpol; thinkpol status | grep -i uplink"))
}
