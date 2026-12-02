//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestLinkThroughputUnderDelay measures device-a →
// server-1 → device-b over reality with netem delay on the router's
// interfaces to the devices and the relay: each link's round trip is the
// row's RTT, the overlay's twice that. It runs only with
// THINKPOL_LAB_THROUGHPUT=1 and judges nothing: the table goes to the
// log. A diagnosis tool; knobs: THINKPOL_LAB_THROUGHPUT_ROWS
// (rtt[/loss[/jitter]],...), THINKPOL_LAB_THROUGHPUT_MODES (on, off: the
// devices' TUN offloads), THINKPOL_LAB_THROUGHPUT_LATE,
// THINKPOL_LAB_THROUGHPUT_HOLD. One row, one mode:
//
//	THINKPOL_LAB_THROUGHPUT=1 THINKPOL_LAB_THROUGHPUT_ROWS=100ms THINKPOL_LAB_THROUGHPUT_MODES=on make lab-gotest PKG=./lab RUN=TestLinkThroughputUnderDelay
func TestLinkThroughputUnderDelay(t *testing.T) {
	if os.Getenv("THINKPOL_LAB_THROUGHPUT") == "" {
		t.Skip("a measurement: THINKPOL_LAB_THROUGHPUT=1 runs it")
	}
	t.Parallel()
	l := lab.Start(t, lab.Upstream().WithConfined(lab.Server1).Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1, lab.Camouflage))
	router, server, devA, devB := l.Node(lab.Router), l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB)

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
	ifaces := []string{router.Interface(lab.NetDevices), router.Interface(lab.NetRelay), router.Interface(lab.NetWorld)}
	type row struct {
		rtt  time.Duration
		loss string
		// jitter is netem's delay jitter on each interface: it reorders
		// the underlay's packets.
		jitter time.Duration
	}
	rows := []row{{rtt: 0}, {rtt: 25 * time.Millisecond}, {rtt: 50 * time.Millisecond}, {rtt: 100 * time.Millisecond}, {rtt: 50 * time.Millisecond, loss: "0.5%"}}
	if s := os.Getenv("THINKPOL_LAB_THROUGHPUT_ROWS"); s != "" {
		rows = nil
		for _, f := range strings.Split(s, ",") {
			rtt, rest, _ := strings.Cut(f, "/")
			loss, jitter, _ := strings.Cut(rest, "/")
			var j time.Duration
			if jitter != "" {
				var err error
				if j, err = time.ParseDuration(jitter); err != nil {
					t.Fatal(err)
				}
			}
			d, err := time.ParseDuration(rtt)
			if err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row{d, loss, j})
		}
	}
	// The first row's impairment goes on before the agents start, so the
	// links' outer TCP sees the delay from its first segment. Switched on
	// under live links (THINKPOL_LAB_THROUGHPUT_LATE), the RTT jump ends
	// cubic's slow start early (HyStart): ssthresh stays tiny and the
	// links take tens of seconds to grow, which the first cells measure.
	applied := -1
	if os.Getenv("THINKPOL_LAB_THROUGHPUT_LATE") == "" && len(rows) > 0 {
		throughputNetem(t, router, ifaces, rows[0].rtt/2, rows[0].jitter, rows[0].loss)
		applied = 0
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

	relayUnderlay := server.IPv4(lab.NetRelay)
	_, relayReachable := execResult(devA, 5*time.Second, "ping", "-c", "1", "-W", "2", s4.String())

	modes := []string{"on", "off"}
	if s := os.Getenv("THINKPOL_LAB_THROUGHPUT_MODES"); s != "" {
		modes = strings.Split(s, ",")
	}
	t.Logf("tun offloads as created: device-a %s, device-b %s", tunOffloads(t, devA, ""), tunOffloads(t, devB, ""))
	var table []string
	for i, r := range rows {
		if i != applied {
			throughputNetem(t, router, ifaces, r.rtt/2, r.jitter, r.loss)
		}
		for _, mode := range modes {
			// The devices' TUNs: "on" leaves them as created (and puts
			// them back), "off" is ethtool -K tso off gso off gro off sg off.
			if mode == "on" || mode == "off" {
				tunOffloads(t, devA, mode)
				tunOffloads(t, devB, mode)
			}
			label := fmt.Sprintf("rtt=%v loss=%s jitter=%v tun=%s", r.rtt, r.loss, r.jitter, mode)
			cells := []string{label, "link_ping=" + pingAvg(t, devA, relayUnderlay), "overlay_ping=" + pingAvg(t, devA, b4)}
			measure := func(name string, f func() string) {
				before := cpuTicks(devA)
				start := time.Now()
				res := f()
				cpu := float64(cpuTicks(devA)-before) / 100 / time.Since(start).Seconds()
				cells = append(cells, fmt.Sprintf("%s=%s cpu_a=%.0f%%", name, res, 100*cpu))
			}
			measure("tcp1_ab", func() string { return tcpRun(t, devA, devB, b4, 1, server) })
			measure("tcp1_ba", func() string { return tcpRun(t, devB, devA, a4, 1, nil) })
			measure("udp20e6_ab", func() string { return udpRun(t, devA, devB, b4, "20e6") })
			measure("udp20e6_ba", func() string { return udpRun(t, devB, devA, a4, "20e6") })
			if relayReachable == nil {
				measure("tcp1_a_to_relay", func() string { return tcpRun(t, devA, server, s4, 1, nil) })
				measure("tcp1_relay_to_a", func() string { return tcpRun(t, server, devA, a4, 1, nil) })
			} else {
				cells = append(cells, "relay=unreachable")
			}
			cells = append(cells, "devA_rss_peak="+peakRSS(devA), "devA_counters="+tunCounters(devA), "devB_counters="+tunCounters(devB), "server_counters="+tunCounters(server))
			line := strings.Join(cells, " | ")
			t.Logf("%s", line)
			table = append(table, line)
		}
	}
	t.Logf("device-a status:\n%s", devA.MustExec(t, "thinkpol", "status", "-json"))
	if d, err := time.ParseDuration(os.Getenv("THINKPOL_LAB_THROUGHPUT_HOLD")); err == nil {
		// Diagnosis by hand: docker exec into the lab's nodes meanwhile.
		t.Logf("holding the lab for %v", d)
		time.Sleep(d)
	}
	throughputNetem(t, router, ifaces, 0, 0, "")
	t.Logf("table:\n%s", strings.Join(table, "\n"))
}

// throughputNetem sets (or, at zero delay and no loss, clears) the delay and loss
// leaving the router on each interface.
func throughputNetem(t *testing.T, router *lab.Node, ifaces []string, delay, jitter time.Duration, loss string) {
	t.Helper()
	var b strings.Builder
	for _, i := range ifaces {
		_, _ = execResult(router, 10*time.Second, "tc", "qdisc", "del", "dev", i, "root")
		if delay == 0 && loss == "" {
			continue
		}
		fmt.Fprintf(&b, "qdisc add dev %s root netem limit 100000 delay %dms", i, delay.Milliseconds())
		if jitter > 0 {
			fmt.Fprintf(&b, " %dms", jitter.Milliseconds())
		}
		if loss != "" {
			b.WriteString(" loss " + loss)
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return
	}
	router.WriteFile(t, "/tmp/throughput-netem", []byte(b.String()))
	router.MustExec(t, "tc", "-batch", "/tmp/throughput-netem")
}

var throughputPingSummary = regexp.MustCompile(`= [0-9.]+/([0-9.]+)/`)

func pingAvg(t *testing.T, from *lab.Node, to netip.Addr) string {
	t.Helper()
	res, err := execResult(from, 30*time.Second, "ping", "-c", "5", "-i", "0.2", "-W", "2", to.String())
	if m := throughputPingSummary.FindStringSubmatch(res.Stdout); m != nil {
		return m[1] + "ms"
	}
	return fmt.Sprintf("?(%v)", err)
}

var perfResultLine = regexp.MustCompile(`(?m)^result (.*)$`)

func perfResult(s string) string {
	if m := perfResultLine.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return "?"
}

func udpRun(t *testing.T, from, to *lab.Node, addr netip.Addr, rate string) string {
	t.Helper()
	recv := to.Start(t, "labperf", "recv", "-proto", "udp", "-addr", addr.String()+":9200", "-idle", "3s")
	waitListening(t, recv)
	snd, err := execResult(from, 60*time.Second, "labperf", "send", "-proto", "udp", "-addr", addr.String()+":9200", "-rate", rate, "-t", "8s")
	if err != nil {
		return fmt.Sprintf("send failed: %v %s", err, snd.Stderr)
	}
	select {
	case <-recv.Done():
	case <-time.After(30 * time.Second):
		_ = recv.Stop()
		return "recv hung"
	}
	return perfResult(recv.Output())
}

// tcpRun runs one TCP transfer. With sample set, from's outer TCP and
// sample's (the relay) are logged mid-transfer.
func tcpRun(t *testing.T, from, to *lab.Node, addr netip.Addr, streams int, sample *lab.Node) string {
	t.Helper()
	p := fmt.Sprint(streams)
	recv := to.Start(t, "labperf", "recv", "-proto", "tcp", "-addr", addr.String()+":9201", "-P", p)
	waitListening(t, recv)
	ssc := make(chan string, 1)
	if sample != nil {
		go func() {
			time.Sleep(3 * time.Second)
			loaded := pingAvg(t, from, addr)
			res, _ := execResult(from, 10*time.Second, "ss", "-tinm", "( sport = :443 or dport = :443 )")
			out := "overlay ping under load: " + loaded + "\n" + res.Stdout
			rr, _ := execResult(sample, 10*time.Second, "ss", "-tinm", "( sport = :443 or dport = :443 )")
			out += "relay:\n" + rr.Stdout
			ssc <- out
		}()
	}
	snd, err := execResult(from, 90*time.Second, "labperf", "send", "-proto", "tcp", "-addr", addr.String()+":9201", "-P", p, "-t", "10s")
	if err != nil {
		_ = recv.Stop()
		return fmt.Sprintf("send failed: %v %s", err, snd.Stderr)
	}
	select {
	case <-recv.Done():
	case <-time.After(60 * time.Second):
		_ = recv.Stop()
		return "recv hung"
	}
	out := perfResult(recv.Output()) + " " + perfResult(snd.Stdout)
	if sample != nil {
		t.Logf("%s outer TCP mid-transfer:\n%s", from.Name, <-ssc)
	}
	return out
}

var tunCounterRe = regexp.MustCompile(`"(router|path)\.(queue_full|too_large|read_errors|write_failed|malformed|no_route)":\s*"?[0-9]+"?`)

// tunOffloads sets a device's TUN offloads on or off (empty: leaves them) and
// returns them as labperf offload prints them.
func tunOffloads(t *testing.T, n *lab.Node, set string) string {
	t.Helper()
	args := []string{"labperf", "offload", "-dev", "thinkpol0"}
	if set != "" {
		args = append(args, "-set", set)
	}
	return perfResult(n.MustExec(t, args...))
}

// cpuTicks is the CPU time, in clock ticks, of every thinkpol process on n.
func cpuTicks(n *lab.Node) int64 {
	res, _ := execResult(n, 10*time.Second, "sh", "-c", "for p in $(pidof thinkpol); do cat /proc/$p/stat; done")
	var total int64
	for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		// Fields after the command's closing parenthesis: utime and
		// stime are the 12th and 13th.
		_, rest, ok := strings.Cut(line, ") ")
		f := strings.Fields(rest)
		if !ok || len(f) < 13 {
			continue
		}
		u, _ := strconv.ParseInt(f[11], 10, 64)
		s, _ := strconv.ParseInt(f[12], 10, 64)
		total += u + s
	}
	return total
}

// peakRSS is the VmHWM of every thinkpol process on n.
func peakRSS(n *lab.Node) string {
	res, _ := execResult(n, 10*time.Second, "sh", "-c", "for p in $(pidof thinkpol); do grep VmHWM /proc/$p/status; done")
	return strings.Join(strings.Fields(res.Stdout), " ")
}

func tunCounters(n *lab.Node) string {
	res, _ := execResult(n, 10*time.Second, "thinkpol", "status", "-json")
	return strings.Join(tunCounterRe.FindAllString(res.Stdout, -1), ",")
}

// waitListening waits until a labperf recv says it listens.
func waitListening(t *testing.T, recv *lab.Process) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(recv.Output(), "listening") {
		if time.Now().After(deadline) {
			t.Fatalf("labperf recv not listening within 10s:\n%s", recv.Output())
		}
		time.Sleep(20 * time.Millisecond)
	}
}
