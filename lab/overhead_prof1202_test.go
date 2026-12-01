//go:build lab

package lab_test

import (
	"encoding/base64"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// prof1202Variant is one configuration of the overhead study.
type prof1202Variant struct {
	name    string
	spec    string // the map
	knobs   string // /tmp/prof1202.knobs on every node
	linkMTU int
	cpus    string // the relay's docker --cpus; "6" is every core of the lab machine
}

var prof1202Variants = map[string]prof1202Variant{
	"base":     {name: "base", spec: "/src/lab/maps/reality.yaml", cpus: "2"},
	"udp":      {name: "udp", spec: "/src/lab/maps/m0.yaml", cpus: "2"},
	"q64":      {name: "q64", spec: "/src/lab/maps/reality.yaml", knobs: "queuelen=64", cpus: "2"},
	"coalesce": {name: "coalesce", spec: "/src/lab/maps/reality.yaml", knobs: "coalesce=16384", cpus: "2"},
	"mtu":      {name: "mtu", spec: "/src/lab/maps/reality.yaml", linkMTU: 9000, cpus: "2"},
	"cpus":     {name: "cpus", spec: "/src/lab/maps/reality.yaml", cpus: "6"},
	"cpus1":    {name: "cpus1", spec: "/src/lab/maps/reality.yaml", cpus: "1"},
	"udpmtu":   {name: "udpmtu", spec: "/src/lab/maps/m0.yaml", linkMTU: 9000, cpus: "2"},
	"cmtu":     {name: "cmtu", spec: "/src/lab/maps/reality.yaml", knobs: "coalesce=16384", linkMTU: 9000, cpus: "2"},
	"best":     {name: "best", spec: "/src/lab/maps/reality.yaml", knobs: "coalesce=16384", cpus: "6"},
}

// TestTunnelOverhead1202 (research, never merged) measures device-a →
// server-1 (container mode) → device-b per variant: throughput, CPU per
// container, and CPU profiles of every thinkpol process during the a→b
// TCP run. THINKPOL_LAB_PROF1202=base,udp,... picks the variants;
// THINKPOL_LAB_PROF1202_OUT is where profiles go on the host.
func TestTunnelOverhead1202(t *testing.T) {
	sel := os.Getenv("THINKPOL_LAB_PROF1202")
	if sel == "" {
		t.Skip("research: THINKPOL_LAB_PROF1202=base,udp,...")
	}
	out := os.Getenv("THINKPOL_LAB_PROF1202_OUT")
	secs := 20
	if s, err := strconv.Atoi(os.Getenv("THINKPOL_LAB_PROF1202_SECS")); err == nil {
		secs = s
	}
	udpRate := "1e9"
	if s := os.Getenv("THINKPOL_LAB_PROF1202_UDPRATE"); s != "" {
		udpRate = s
	}
	l := lab.Start(t, lab.Upstream().WithConfined(lab.Server1).Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1, lab.Camouflage))
	router, server, devA, devB := l.Node(lab.Router), l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB)
	camouflage := lab.StartCamouflage(t, l)
	nodes := map[string]*lab.Node{"server-1": server, "device-a": devA, "device-b": devB}
	for name, n := range nodes {
		res, _ := execResult(n, 10*time.Second, "sh", "-c", "nproc; cat /sys/fs/cgroup/cpu.max 2>&1; uname -r")
		t.Logf("PROF %s nproc/cpu.max/kernel: %s", name, strings.Join(strings.Fields(res.Stdout), " "))
	}

	var table []string
	row := func(cells ...string) {
		line := strings.Join(cells, " | ")
		t.Logf("PROF ROW %s", line)
		table = append(table, line)
	}

	// The underlay alone: device to device on one bridge, and device to
	// the relay through the router.
	if os.Getenv("THINKPOL_LAB_PROF1202_UNDERLAY") != "" {
		bU := devB.IPv4(lab.NetDevices)
		row(append([]string{"underlay a->b"}, measure1202(t, nodes, func() string { return tcpRunFor(t, devA, devB, bU.String(), secs) })...)...)
		row(append([]string{"underlay b->a"}, measure1202(t, nodes, func() string { return tcpRunFor(t, devB, devA, devA.IPv4(lab.NetDevices).String(), secs) })...)...)
		row(append([]string{"underlay a->relay"}, measure1202(t, nodes, func() string {
			return tcpRunFor(t, devA, server, server.IPv4(lab.NetRelay).String(), secs)
		})...)...)
	}
	if os.Getenv("THINKPOL_LAB_PROF1202_KWG") != "" {
		kernelWG1202(t, devA, devB)
		row(append([]string{"kernel-wg a->b"}, measure1202(t, nodes, func() string { return tcpRunFor(t, devA, devB, "10.99.0.2", secs) })...)...)
		row(append([]string{"kernel-wg b->a"}, measure1202(t, nodes, func() string { return tcpRunFor(t, devB, devA, "10.99.0.1", secs) })...)...)
		row(append([]string{"kernel-wg udp a->b"}, measure1202(t, nodes, func() string { return udpRunAt(t, devA, devB, "10.99.0.2", udpRate) })...)...)
		devA.MustExec(t, "ip", "link", "del", "wgk")
		devB.MustExec(t, "ip", "link", "del", "wgk")
	}

	space := newM0SpaceOn(t, router, server, lab.NetRelay)
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
	for _, vn := range strings.Split(sel, ",") {
		if vn == "none" {
			continue
		}
		v, ok := prof1202Variants[vn]
		if !ok {
			t.Fatalf("no variant %q", vn)
		}
		upd := exec.Command("docker", "update", "--cpus", v.cpus, server.Container)
		if b, err := upd.CombinedOutput(); err != nil {
			t.Fatalf("docker update: %v %s", err, b)
		}
		for _, n := range nodes {
			n.WriteFile(t, "/tmp/prof1202.knobs", []byte(v.knobs+"\n"))
			_, _ = execResult(n, 10*time.Second, "sh", "-c", "rm -f /tmp/prof1202-*.pprof")
		}
		space.spec = v.spec
		envelope, version := space.build(t)
		for name, n := range nodes {
			_, _ = execResult(n, 10*time.Second, "sh", "-c", "rm -rf "+stateDir+"/*")
			space.install(t, n, name, envelope)
		}
		server.WriteFile(t, stateDir+"/node.json", []byte(containerNodeFile))
		server.MustExec(t, "chmod", "600", stateDir+"/node.json")
		var args []string
		if v.linkMTU != 0 {
			args = []string{"-link-mtu", strconv.Itoa(v.linkMTU)}
		}
		up := startUp(t, server, args...)
		waitStatus(t, server, inMode("server"), mapApplied(version))
		waitLog(t, up, workerApplied(version))
		upA := startUp(t, devA, args...)
		upB := startUp(t, devB, args...)
		st := waitStatus(t, devA, mapApplied(version))
		waitStatus(t, devB, mapApplied(version))
		a4, _ := space.overlay(2)
		b4, _ := space.overlay(3)
		ping(t, devA, b4)
		ping(t, devB, a4)
		mtu := 0
		if st.DataPlane != nil {
			mtu = st.DataPlane.MTU
		}
		res, _ := execResult(server, 10*time.Second, "cat", "/sys/fs/cgroup/cpu.max")
		label := fmt.Sprintf("%s mtu=%d relay_cpu.max=%s", v.name, mtu, strings.TrimSpace(res.Stdout))
		idle := pingAvg(t, devA, b4)

		tag := fmt.Sprintf("%s%d", v.name, time.Now().Unix()%100000)
		cells := measure1202(t, nodes, func() string {
			go func() {
				time.Sleep(3 * time.Second)
				for _, n := range nodes {
					n.WriteFile(t, "/tmp/prof1202.trigger", []byte(fmt.Sprintf("%s %d\n", tag, secs-6)))
				}
			}()
			return tcpRunFor(t, devA, devB, b4.String(), secs)
		})
		row(append([]string{label + " tcp a->b", "ping_idle=" + idle}, cells...)...)
		ss, _ := execResult(devA, 10*time.Second, "ss", "-tin", "( sport = :443 or dport = :443 )")
		t.Logf("PROF %s device-a outer TCP after a->b:\n%s", v.name, ss.Stdout)
		row(append([]string{label + " tcp b->a"}, measure1202(t, nodes, func() string { return tcpRunFor(t, devB, devA, a4.String(), secs) })...)...)
		row(append([]string{label + " udp a->b " + udpRate}, measure1202(t, nodes, func() string { return udpRunAt(t, devA, devB, b4.String(), udpRate) })...)...)
		row(label+" counters", "devA="+counters(devA), "devB="+counters(devB), "relay="+counters(server))

		time.Sleep(2 * time.Second) // the profiles' last writes
		if out != "" {
			for name, n := range nodes {
				files, _ := execResult(n, 10*time.Second, "sh", "-c", "ls /tmp/prof1202-"+tag+"-*.pprof")
				for _, f := range strings.Fields(files.Stdout) {
					b64 := n.MustExec(t, "base64", "-w0", f)
					raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
					if err != nil {
						t.Fatal(err)
					}
					dst := filepath.Join(out, v.name+"-"+name+"-"+strings.TrimPrefix(filepath.Base(f), "prof1202-"+tag+"-"))
					if err := os.WriteFile(dst, raw, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		_ = upA.Stop()
		_ = upB.Stop()
		_ = up.Stop()
		time.Sleep(time.Second)
	}
	t.Logf("PROF table:\n%s", strings.Join(table, "\n"))
}

// measure1202 runs f and adds the CPU each container and its thinkpol
// processes used meanwhile, as a share of one CPU.
func measure1202(t *testing.T, nodes map[string]*lab.Node, f func() string) []string {
	t.Helper()
	names := []string{"device-a", "server-1", "device-b"}
	cg := map[string]int64{}
	tp := map[string]int64{}
	for _, name := range names {
		cg[name] = cgroupUsec(nodes[name])
		tp[name] = cpuTicks(nodes[name])
	}
	start := time.Now()
	res := f()
	el := time.Since(start).Seconds()
	cells := []string{res}
	for _, name := range names {
		c := float64(cgroupUsec(nodes[name])-cg[name]) / 1e6 / el
		p := float64(cpuTicks(nodes[name])-tp[name]) / 100 / el
		cells = append(cells, fmt.Sprintf("%s cg=%.0f%% tp=%.0f%%", name, 100*c, 100*p))
	}
	return cells
}

func cgroupUsec(n *lab.Node) int64 {
	res, _ := execResult(n, 10*time.Second, "cat", "/sys/fs/cgroup/cpu.stat")
	for _, line := range strings.Split(res.Stdout, "\n") {
		if v, ok := strings.CutPrefix(line, "usage_usec "); ok {
			u, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return u
		}
	}
	return 0
}

func tcpRunFor(t *testing.T, from, to *lab.Node, addr string, secs int) string {
	t.Helper()
	recv := to.Start(t, "labperf", "recv", "-proto", "tcp", "-addr", addr+":9201", "-P", "1")
	time.Sleep(500 * time.Millisecond)
	snd, err := execResult(from, time.Duration(secs+60)*time.Second, "labperf", "send", "-proto", "tcp", "-addr", addr+":9201", "-P", "1", "-t", fmt.Sprintf("%ds", secs))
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
	return result(recv.Output()) + " " + result(snd.Stdout)
}

func udpRunAt(t *testing.T, from, to *lab.Node, addr, rate string) string {
	t.Helper()
	recv := to.Start(t, "labperf", "recv", "-proto", "udp", "-addr", addr+":9200", "-idle", "3s")
	time.Sleep(500 * time.Millisecond)
	snd, err := execResult(from, 60*time.Second, "labperf", "send", "-proto", "udp", "-addr", addr+":9200", "-rate", rate, "-size", "1200", "-t", "10s")
	if err != nil {
		return fmt.Sprintf("send failed: %v %s", err, snd.Stderr)
	}
	select {
	case <-recv.Done():
	case <-time.After(30 * time.Second):
		_ = recv.Stop()
		return "recv hung"
	}
	return result(recv.Output()) + " " + result(snd.Stdout)
}

// kernelWG1202 links device-a (10.99.0.1) and device-b (10.99.0.2) with
// the kernel's WireGuard, directly over the devices' bridge.
func kernelWG1202(t *testing.T, a, b *lab.Node) {
	t.Helper()
	keys := map[*lab.Node][2]string{}
	for _, n := range []*lab.Node{a, b} {
		priv := strings.TrimSpace(n.MustExec(t, "sh", "-c", "wg genkey | tee /tmp/wgk.key"))
		pub := strings.TrimSpace(n.MustExec(t, "sh", "-c", "wg pubkey < /tmp/wgk.key"))
		keys[n] = [2]string{priv, pub}
	}
	setup := func(n, peer *lab.Node, self, other string) {
		n.MustExec(t, "ip", "link", "add", "wgk", "type", "wireguard")
		n.MustExec(t, "wg", "set", "wgk", "private-key", "/tmp/wgk.key", "listen-port", "51820",
			"peer", keys[peer][1], "endpoint", peer.IPv4(lab.NetDevices).String()+":51820", "allowed-ips", other+"/32")
		n.MustExec(t, "ip", "addr", "add", self+"/24", "dev", "wgk")
		n.MustExec(t, "ip", "link", "set", "wgk", "mtu", "1420", "up")
	}
	setup(a, b, "10.99.0.1", "10.99.0.2")
	setup(b, a, "10.99.0.2", "10.99.0.1")
	ping(t, a, netip.MustParseAddr("10.99.0.2"))
}
