//go:build lab

package lab_test

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestMachinesMeetWithoutTheirServers: device-a and server-2, each behind a home router
// (homes), with the relay between them gone.
//
//   - device-a moves behind another router. By a relay for notes and a STUN server on the
//     internet node they find each other within half a minute, and device-a reaches what
//     is behind server-2.
//   - Those gone too, and both machines restarted: neither moved, so the last way is
//     found again.
//
// The kill switch is on all along, and lets nothing else out to those two.
func TestMachinesMeetWithoutTheirServers(t *testing.T) {
	t.Parallel()
	l := homes(t, false)
	dev, home, inet := l.Node(lab.DeviceA), l.Node(lab.Server2), l.Node(lab.Internet)
	site := inet.IPv4(lab.NetServers)
	meet := inet.Start(t, "labmeet")
	waitListeners(t, inet, 443, 1)
	inet.MustExec(t, "sh", "-c", fmt.Sprintf("echo %v www.example.net >>/etc/hosts", site))
	up := meetingSpace(t, l, fmt.Sprintf(`space: {stun: ["%v:3478"], nostr: ["wss://www.example.net"]}`, site))

	if came := meet.Output(); strings.Contains(came, "stun") {
		t.Errorf("a STUN server was asked beside the space's own:\n%s", came)
	}
	goneServer(t, l)
	sent := l.Node(elsewhere).Capture(t, "")
	moved := time.Now()
	dev.MustExec(t, "ip", "route", "replace", "default", "via", l.Node(elsewhere).IPv4(lab.NetDevices).String())
	own := dev.Capture(t, "")
	for time.Since(moved) < 33*time.Second {
		if _, err := execRead(dev, 5*time.Second, "ping", "-c", "1", "-W", "1", site.String()); err == nil {
			break
		}
	}
	if time.Since(moved) > 30*time.Second { // DEBUG
		for _, p := range own.Stop() {
			t.Log("dev", p)
		}
		for _, p := range sent.Stop() {
			t.Log("elsewhere", p)
		}
		out, _ := execRead(dev, 5*time.Second, "sh", "-c", "ip rule; ip route; nft list ruleset")
		t.Log(out)
		out, _ = execRead(l.Node(elsewhere), 5*time.Second, "sh", "-c", "ip rule; ip route; ip a; nft list ruleset; sysctl net.ipv4.ip_forward")
		t.Log(out)
	}
	reaches(t, dev, site, 30*time.Second)
	t.Logf("server-2 is reached %v after the move", time.Since(moved))
	for _, came := range []string{"nostr", "stun"} {
		if !strings.Contains(meet.Output(), came+" from") {
			t.Errorf("nobody came by %s:\n%s", came, meet.Output())
		}
	}

	past := "so-bindtodevice=" + dev.Interface(lab.NetDevices)
	for _, args := range [][]string{
		{"sh", "-c", fmt.Sprintf("echo leak | socat - UDP:%v:3478,%s", site, past)},
		{"socat", "-u", fmt.Sprintf("TCP:%v:443,connect-timeout=2,%s", site, past), "OPEN:/dev/null"},
	} {
		if _, err := execResult(dev, 10*time.Second, args...); err == nil && args[0] == "socat" {
			t.Error("another program reached the relay past the kill switch")
		}
	}

	known := []netip.Addr{site, l.Node(lab.Server1).IPv4(lab.NetServers), l.Node("provider-b").IPv4(lab.NetServers), l.Node(homeRouterB).IPv4("provider-b"), home.IPv4(netHome)}
	for _, p := range sent.Stop() {
		out := p.Network == lab.NetDevices && p.Src == dev.IPv4(lab.NetDevices)
		if out && (!slices.Contains(known, p.Dst) || strings.HasPrefix(string(p.Payload), "leak")) {
			t.Fatalf("device-a sent %v", p)
		}
	}

	_ = meet.Stop()
	for _, p := range up {
		_ = p.Stop()
	}
	again := time.Now()
	for _, n := range []*lab.Node{home, dev} {
		startUp(t, n)
	}
	reaches(t, dev, site, time.Minute)
	t.Logf("the last way is back %v after a restart of both", time.Since(again))
}

// TestNobodyOutsideTheSpaceIsAsked: the same loss in a space without the two keys, which
// ends the connection: not one packet goes to the relay for notes or the STUN server.
func TestNobodyOutsideTheSpaceIsAsked(t *testing.T) {
	t.Parallel()
	l := homes(t, false)
	dev, inet := l.Node(lab.DeviceA), l.Node(lab.Internet)
	meet := inet.Start(t, "labmeet")
	waitListeners(t, inet, 443, 1)
	came := inet.Capture(t, "tcp port 443 or udp port 3478")
	meetingSpace(t, l, "")
	goneServer(t, l)
	dev.MustExec(t, "ip", "route", "replace", "default", "via", l.Node(elsewhere).IPv4(lab.NetDevices).String())
	lost := func(st nodeStatus) error {
		if activeLink("p2p")(st) == nil {
			return errors.New("still linked")
		}
		return nil
	}
	waitStatusFor(t, dev, time.Minute, nil, lost)
	time.Sleep(45 * time.Second) //nolint:forbidigo // that nothing is sent has no event to wait for
	waitStatusFor(t, dev, 10*time.Second, nil, lost)
	if ps := came.Stop(); len(ps) > 0 {
		t.Errorf("%d packets, the first %v; %s", len(ps), ps[0], meet.Output())
	}
}

// meetingSpace runs lab/maps/p2p.yaml with more in it, until device-a has a p2p
// link to server-2, whose processes come first in what it returns.
func meetingSpace(t *testing.T, l *lab.Lab, more string) []*lab.Process {
	t.Helper()
	dev, relay, home, inet := l.Node(lab.DeviceA), l.Node(lab.Server1), l.Node(lab.Server2), l.Node(lab.Internet)
	space := &m0Space{builder: inet, spec: "/tmp/m0/meeting.yaml", env: []string{"SERVER_1_IPV4=" + relay.IPv4(lab.NetServers).String()}}
	inet.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		{ cat /src/lab/maps/p2p.yaml; echo; echo "$1"; } >meeting.yaml
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys server-1 server-2 device-a >/dev/null`, "sh", more)
	envelope, version := space.build(t)
	allowed := egressTo(netip.PrefixFrom(inet.IPv4(lab.NetServers), 24).Masked())
	for _, n := range []*lab.Node{relay, home, dev} {
		space.install(t, n, n.Name, envelope)
	}
	configure(t, relay, allowed)
	configure(t, home, allowed)
	configure(t, dev, `{"log_level": "debug", "device": {"defaults": {"kill_switch": true}}}`)
	startUp(t, relay)
	up := []*lab.Process{startUp(t, home), startUp(t, dev)}
	waitStatusFor(t, dev, 2*time.Minute, nil, mapApplied(version), activeLink("p2p"), health("ok"))
	return up
}

func goneServer(t *testing.T, l *lab.Lab) {
	t.Helper()
	l.Node(lab.Server1).MustExec(t, "nft", `table inet gone {
		chain in { type filter hook input priority -10; iifname != lo drop; }
		chain out { type filter hook output priority -10; oifname != lo drop; }
	}`)
}

func reaches(t *testing.T, from *lab.Node, to netip.Addr, within time.Duration) {
	t.Helper()
	lab.Eventually(t, within, func() error {
		_, err := execRead(from, 5*time.Second, "ping", "-c", "1", "-W", "1", to.String())
		return err
	})
}
