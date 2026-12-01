//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestLinkThroughputUnderDelay (TP-299 diagnosis) measures device-a →
// server-1 → device-b over reality with netem delay on the router's
// interfaces to the devices and the relay: each link's round trip is the
// row's RTT, the overlay's twice that. It runs only with
// THINKPOL_LAB_TP299=1 and judges nothing: the table goes to the log.
func TestLinkThroughputUnderDelay(t *testing.T) {
	if os.Getenv("THINKPOL_LAB_TP299") == "" {
		t.Skip("a measurement for TP-299: THINKPOL_LAB_TP299=1")
	}
	t.Parallel()
	l := lab.Start(t, lab.Upstream().WithConfined(lab.Server1).Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1, lab.Camouflage))
	router, server, devA, devB := l.Node(lab.Router), l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB)

	if os.Getenv("THINKPOL_LAB_TP299_NOWSCALE") != "" {
		// A hop without window scaling: the router strips the option
		// from every SYN it forwards, so both ends advertise at most
		// 64 KiB.
		router.WriteFile(t, "/tmp/tp299-nowscale.nft", []byte("table inet tp299 {\n\tchain fwd {\n\t\ttype filter hook forward priority -300; policy accept;\n\t\ttcp flags syn reset tcp option window\n\t}\n}\n"))
		router.MustExec(t, "nft", "-f", "/tmp/tp299-nowscale.nft")
	}
	camouflage := lab.StartCamouflage(t, l)
	// One segment per skb on every sender, so netem drops packets as a
	// real path does, not whole GSO super-packets.
	for _, n := range []*lab.Node{devA, devB, server, l.Node(lab.Camouflage)} {
		for _, nw := range []string{lab.NetDevices, lab.NetRelay, lab.NetWorld} {
			if i := n.Interface(nw); i != "" {
				n.MustExec(t, "ip", "link", "set", "dev", i, "gso_max_segs", "1")
			}
		}
	}
	space := newM0SpaceOn(t, router, server, lab.NetRelay)
	space.spec = "/src/lab/maps/reality.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
	envelope, version := space.build(t)
	for name, n := range map[string]*lab.Node{"server-1": server, "device-a": devA, "device-b": devB} {
		space.install(t, n, name, envelope)
	}
	server.WriteFile(t, stateDir+"/node.json", []byte(containerNodeFile))
	server.MustExec(t, "chmod", "600", stateDir+"/node.json")
	up := startUp(t, server)
	waitStatus(t, server, inMode("server"), mapApplied(version))
	waitLog(t, up, workerApplied(version))
	startUp(t, devA)
	startUp(t, devB)
	waitStatus(t, devA, mapApplied(version))
	waitStatus(t, devB, mapApplied(version))
	s4, _ := space.overlay(1)
	a4, _ := space.overlay(2)
	b4, _ := space.overlay(3)
	ping(t, devA, b4)
	ping(t, devB, a4)

	ifaces := []string{router.Interface(lab.NetDevices), router.Interface(lab.NetRelay), router.Interface(lab.NetWorld)}
	world := l.Node(lab.Camouflage)
	worldAddr := world.IPv4(lab.NetWorld)
	relayUnderlay := server.IPv4(lab.NetRelay)
	_, relayReachable := execResult(devA, 5*time.Second, "ping", "-c", "1", "-W", "2", s4.String())

	type row struct {
		rtt  time.Duration
		loss string
	}
	rows := []row{{0, ""}, {25 * time.Millisecond, ""}, {50 * time.Millisecond, ""}, {100 * time.Millisecond, ""}, {50 * time.Millisecond, "0.5%"}}
	if s := os.Getenv("THINKPOL_LAB_TP299_ROWS"); s != "" {
		rows = nil
		for _, f := range strings.Split(s, ",") {
			rtt, loss, _ := strings.Cut(f, "/")
			d, err := time.ParseDuration(rtt)
			if err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row{d, loss})
		}
	}
	var table []string
	for _, r := range rows {
		netem(t, router, ifaces, r.rtt/2, r.loss)
		label := fmt.Sprintf("rtt=%v loss=%s", r.rtt, r.loss)
		linkRTT := pingAvg(t, devA, relayUnderlay)
		overlayRTT := pingAvg(t, devA, b4)
		cells := []string{label, "link_ping=" + linkRTT, "overlay_ping=" + overlayRTT}
		for _, rate := range []string{"5e6", "20e6", "50e6"} {
			cells = append(cells, "udp"+rate+"="+udpRun(t, devA, devB, b4, rate))
		}
		cells = append(cells, "tcp1="+tcpRun(t, devA, devB, b4, 1, true))
		cells = append(cells, "tcp4="+tcpRun(t, devA, devB, b4, 4, false))
		cells = append(cells, "tcp1_ba="+tcpRun(t, devB, devA, a4, 1, false))
		if relayReachable == nil {
			cells = append(cells, "tcp1_a_to_relay="+tcpRun(t, devA, server, s4, 1, false), "tcp1_relay_to_a="+tcpRun(t, server, devA, a4, 1, false), "udp20e6_a_to_relay="+udpRun(t, devA, server, s4, "20e6"))
		} else {
			cells = append(cells, "relay=unreachable")
		}
		// The same path without thinkpol: device-a and the camouflage node,
		// across the router with the same netem, plain TCP.
		cells = append(cells, "plain_a_to_world="+tcpRun(t, devA, world, worldAddr, 1, false), "plain_world_to_a="+tcpRun(t, world, devA, devA.IPv4(lab.NetDevices), 1, false))
		cells = append(cells, "devA_counters="+counters(devA), "server_counters="+counters(server))
		line := strings.Join(cells, " | ")
		t.Logf("TP299 %s", line)
		table = append(table, line)
	}
	netem(t, router, ifaces, 0, "")
	t.Logf("TP299 table:\n%s", strings.Join(table, "\n"))
}

// netem sets (or, at zero delay and no loss, clears) the delay and loss
// leaving the router on each interface.
func netem(t *testing.T, router *lab.Node, ifaces []string, delay time.Duration, loss string) {
	t.Helper()
	var b strings.Builder
	for _, i := range ifaces {
		_, _ = execResult(router, 10*time.Second, "tc", "qdisc", "del", "dev", i, "root")
		if delay == 0 && loss == "" {
			continue
		}
		fmt.Fprintf(&b, "qdisc add dev %s root netem limit 100000 delay %dms", i, delay.Milliseconds())
		if loss != "" {
			b.WriteString(" loss " + loss)
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return
	}
	router.WriteFile(t, "/tmp/tp299-netem", []byte(b.String()))
	router.MustExec(t, "tc", "-batch", "/tmp/tp299-netem")
}

var tp299PingSummary = regexp.MustCompile(`= [0-9.]+/([0-9.]+)/`)

func pingAvg(t *testing.T, from *lab.Node, to netip.Addr) string {
	t.Helper()
	res, err := execResult(from, 30*time.Second, "ping", "-c", "5", "-i", "0.2", "-W", "2", to.String())
	if m := tp299PingSummary.FindStringSubmatch(res.Stdout); m != nil {
		return m[1] + "ms"
	}
	return fmt.Sprintf("?(%v)", err)
}

var tp299ResultLine = regexp.MustCompile(`(?m)^result (.*)$`)

func result(s string) string {
	if m := tp299ResultLine.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return "?"
}

func udpRun(t *testing.T, from, to *lab.Node, addr netip.Addr, rate string) string {
	t.Helper()
	recv := to.Start(t, "labperf", "recv", "-proto", "udp", "-addr", addr.String()+":9200", "-idle", "3s")
	time.Sleep(500 * time.Millisecond)
	snd, err := execResult(from, 60*time.Second, "labperf", "send", "-proto", "udp", "-addr", addr.String()+":9200", "-rate", rate, "-t", "8s")
	if err != nil {
		return fmt.Sprintf("send failed: %v %s", err, snd.Stderr)
	}
	select {
	case <-recv.Done():
	case <-time.After(30 * time.Second):
		recv.Stop()
		return "recv hung"
	}
	return result(recv.Output())
}

func tcpRun(t *testing.T, from, to *lab.Node, addr netip.Addr, streams int, sample bool) string {
	t.Helper()
	p := fmt.Sprint(streams)
	recv := to.Start(t, "labperf", "recv", "-proto", "tcp", "-addr", addr.String()+":9201", "-P", p)
	time.Sleep(500 * time.Millisecond)
	ssc := make(chan string, 1)
	if sample {
		go func() {
			time.Sleep(3 * time.Second)
			loaded := pingAvg(t, from, addr)
			res, _ := execResult(from, 10*time.Second, "ss", "-tinm", "( sport = :443 or dport = :443 )")
			ssc <- "overlay ping under load: " + loaded + "\n" + res.Stdout
		}()
	}
	snd, err := execResult(from, 90*time.Second, "labperf", "send", "-proto", "tcp", "-addr", addr.String()+":9201", "-P", p, "-t", "10s")
	if err != nil {
		recv.Stop()
		return fmt.Sprintf("send failed: %v %s", err, snd.Stderr)
	}
	select {
	case <-recv.Done():
	case <-time.After(60 * time.Second):
		recv.Stop()
		return "recv hung"
	}
	out := result(recv.Output()) + " " + result(snd.Stdout)
	if sample {
		t.Logf("TP299 %s outer TCP mid-transfer:\n%s", from.Name, <-ssc)
	}
	return out
}

var counterRe = regexp.MustCompile(`"[a-z_.]*(queue_full|dropped|too_large)[a-z_.]*":\s*[0-9]+`)

func counters(n *lab.Node) string {
	res, _ := execResult(n, 10*time.Second, "thinkpol", "status", "-json")
	return strings.Join(counterRe.FindAllString(res.Stdout, -1), ",")
}
