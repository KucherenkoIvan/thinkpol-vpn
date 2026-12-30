//go:build lab

package lab_test

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// containerLab starts a lab whose confined node is a real container, with
// the runbook's run line (lab.NodeSpec.Confined): every capability dropped
// but four, no new privileges, Docker's default AppArmor and seccomp
// profiles, a read-only root and /proc/sys, sysctls and limits. Only a test
// on the host can: labctl runs those named TestContainer… there. They
// don't run beside each other: they share a network namespace.
func containerLab(t *testing.T, topo lab.Topology) *lab.Lab {
	t.Helper()
	if os.Getenv(lab.HubEnv) == "" {
		t.Skip("runs on the host")
	}
	return lab.Start(t, topo)
}

// TestContainerRelay runs server-1 in container mode in a real container
// (containerLab), and device-a and device-b link through it over reality: a
// ping each way and a TCP transfer device to device, relayed by its worker.
// Docker's file of what the container writes has why a start failed, and of the run after
// it, with a link lost and back, nothing: that is in `thinkpol logs`.
func TestContainerRelay(t *testing.T) {
	l := containerLab(t, lab.Upstream().WithConfined(lab.Server1).Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1, lab.Camouflage))
	server, devA, devB := l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB)
	checkConfined(t, server)

	camouflage := lab.StartCamouflage(t, l)
	space := newM0SpaceOn(t, l.Node(lab.Router), server, lab.NetRelay)
	space.spec = "/src/lab/maps/reality.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
	envelope, version := space.build(t)
	nodes := map[string]*lab.Node{"server-1": server, "device-a": devA, "device-b": devB}
	for name, n := range nodes {
		space.install(t, n, name, envelope)
	}
	// The runbook's command for a container's config.json: it takes the
	// container for one, and what it writes starts the server.
	server.MustExec(t, "rm", configPath)
	asFirst := append([]string{"sh", "-c", `exec "$@" >/proc/1/fd/1 2>/proc/1/fd/2`, "sh"}, upCommand(nil)...)
	if _, err := execResult(server, execTimeout, asFirst...); err == nil {
		t.Fatal("it starts without a config.json")
	}
	var refusal string
	lab.Eventually(t, execTimeout, func() error { // Docker writes its file on its own time
		if refusal = dockerLog(t, server); !strings.HasSuffix(refusal, "\n") {
			return errors.New("nothing in Docker's file of the start that failed")
		}
		return nil
	})
	server.MustExec(t, "thinkpol", "config", "init", "-isolation", "container", "-allow", "ingress,relay", "-transports", "reality")
	server.MustExec(t, "thinkpol", "config", "check")

	server.Start(t, asFirst...)
	waitStatus(t, server, closedOff(true), mapApplied(version))
	log := followLog(t, server)
	waitLog(t, log, workerApplied(version))
	upA := startUp(t, devA)
	startUp(t, devB)
	waitStatus(t, devA, mapApplied(version))
	waitStatus(t, devB, mapApplied(version))

	a4, a6 := space.overlay(2)
	b4, b6 := space.overlay(3)
	ping(t, devA, b4)
	ping(t, devA, b6)
	ping(t, devB, a4)
	ping(t, devB, a6)
	transfer(t, devA, devB, b4)
	transfer(t, devB, devA, a6)

	_ = upA.Stop()
	waitLog(t, log, linkClosed.String())
	startUp(t, devA)
	waitStatus(t, devA, mapApplied(version), linkUp)
	ping(t, devA, b4)
	waitLog(t, log, `(?s)`+linkClosed.String()+`.*msg="link up"`)
	if got := dockerLog(t, server); got != refusal {
		t.Errorf("Docker's file has more than the start that failed:\n%s", got)
	}

	checkContainerWorker(t, server)
	server.MustExec(t, "nft", "list", "chain", "inet", supervisor.TableName, "worker_out")
}

func dockerLog(t *testing.T, n *lab.Node) string {
	t.Helper()
	out, err := n.DockerLog(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("docker logs of %s:\n%s", n.Name, out)
	return out
}

// TestContainerExit runs server-2, device-a's exit, in container mode in a
// real container (containerLab): device-a's requests reach the internet
// node through server-1 and server-2, and leave from server-2's address,
// through the container's table (the space's forwarding, masqueraded to
// the uplink).
func TestContainerExit(t *testing.T) {
	l := containerLab(t, lab.Standard().WithConfined(lab.Server2).Only(lab.Router, lab.DeviceA, lab.Server1, lab.Server2, lab.Internet))
	s1, s2, devA, inet := l.Node(lab.Server1), l.Node(lab.Server2), l.Node(lab.DeviceA), l.Node(lab.Internet)
	checkConfined(t, s2)
	inet4, exit4 := inet.IPv4(lab.NetServers), s2.IPv4(lab.NetRelay)
	// The lab's networks are private, which egress and dials refuse
	// unless the node says otherwise: the internet's, and server-2's for
	// server-1's dial to it.
	allowed := egressTo(netip.PrefixFrom(inet4, 24).Masked(), netip.PrefixFrom(exit4, 24).Masked())
	space := &m0Space{builder: inet, spec: "/src/lab/maps/egress.yaml", env: []string{
		"SERVER_1_IPV4=" + s1.IPv4(lab.NetServers).String(), "SERVER_2_IPV4=" + exit4.String(),
		"SERVER_2_EGRESS=true", "EXIT=server-2",
	}}
	space.builder.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys server-1 server-2 server-3 device-a >/dev/null`)
	inet.MustExec(t, "sh", "-ec", "echo egress-ok > /var/www/html/index.html && nginx")
	envelope, version := space.build(t)
	nodes := map[string]*lab.Node{"server-1": s1, "server-2": s2, "device-a": devA}
	for name, n := range nodes {
		space.install(t, n, name, envelope)
	}
	configure(t, s1, allowed)
	configure(t, s2, allowed, containerIsolation)
	for _, n := range nodes {
		startUp(t, n)
	}
	waitLog(t, followLog(t, s2), `msg="map applied" .*version=`+version+` .*egress=on `)
	waitStatus(t, s2, mapApplied(version))
	waitStatus(t, devA, mapApplied(version))

	url := "http://" + inet4.String() + "/"
	web := inet.Capture(t, "tcp port 80")
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		logNetState(t, s2)
		for _, p := range web.Stop() {
			t.Logf("the internet saw %s -> %s:%d (outgoing %v)", p.Src, p.Dst, p.DstPort, p.Outgoing)
		}
		res, err := execResult(s2, execTimeout, "curl", "-sS", "--max-time", "3", url)
		t.Logf("server-2's own curl: %v %s%s", err, res.Stdout, res.Stderr)
		logNetState(t, inet)
	})
	lab.Eventually(t, 60*time.Second, func() error {
		connected, out, err := curlFrom(devA, 3*time.Second, url)
		if err != nil || !connected || strings.TrimSpace(out) != "egress-ok" {
			return fmt.Errorf("%s: %q, connected %v, %v", url, out, connected, err)
		}
		return nil
	})
	ping(t, devA, inet4)
	from := map[netip.Addr]int{}
	for _, p := range web.Stop() {
		if !p.Outgoing && p.DstPort == 80 {
			from[p.Src]++
		}
	}
	if from[exit4] == 0 || len(from) != 1 {
		t.Fatalf("the internet saw requests from %v; want only server-2's %s", from, exit4)
	}
	accept := s2.MustExec(t, "nft", "list", "chain", "inet", supervisor.TableName, "space_accept")
	if want := `oifname "` + s2.Interface(lab.NetRelay) + `" meta nfproto ipv4 accept`; !strings.Contains(accept, want) {
		t.Errorf("the container's table doesn't forward the exit's IPv4 egress (%s):\n%s", want, accept)
	}
	checkContainerWorker(t, s2)
}

// logNetState logs what node n's network does: its tables with their
// counters, links, addresses, routes and rules, forwarding sysctls and IP
// counters.
func logNetState(t *testing.T, n *lab.Node) {
	t.Helper()
	for _, cmd := range [][]string{
		{"nft", "list", "ruleset"}, {"ip", "-d", "link"}, {"ip", "addr"}, {"ip", "route", "show", "table", "all"},
		{"ip", "rule"}, {"sh", "-c", "grep -H . /proc/sys/net/ipv4/conf/*/forwarding /proc/sys/net/ipv4/conf/*/rp_filter"},
		{"cat", "/proc/net/snmp"},
	} {
		res, err := execResult(n, execTimeout, cmd...)
		t.Logf("%s: %v %v:\n%s%s", n.Name, cmd, err, res.Stdout, res.Stderr)
	}
}

// checkConfined checks a confined node's container is what the run line
// says, before anything runs in it: its capabilities, no new privileges,
// a seccomp filter, Docker's AppArmor profile where the kernel has
// AppArmor, and nothing writable but its tmpfs.
func checkConfined(t *testing.T, n *lab.Node) {
	t.Helper()
	confinedCaps := []string{"NET_ADMIN", "SETUID", "SETGID", "KILL"}
	st := procStatus(t, n, "1")
	if bnd, _ := strconv.ParseUint(st["CapBnd"], 16, 64); bnd != capBits(confinedCaps...) {
		t.Fatalf("the container's bounding set is %s, want %016x (%v)", st["CapBnd"], capBits(confinedCaps...), confinedCaps)
	}
	if st["NoNewPrivs"] != "1" || st["Seccomp"] != "2" {
		t.Fatalf("NoNewPrivs %q, Seccomp %q: want no new privileges and a seccomp filter", st["NoNewPrivs"], st["Seccomp"])
	}
	for _, path := range []string{"/proc/sys/net/ipv4/ip_forward", "/proc/sys/net/ipv6/conf/default/accept_ra", "/usr/local/written"} {
		if res, err := execResult(n, execTimeout, "sh", "-c", `echo 1 > "$0"`, path); err == nil {
			t.Fatalf("%s is writable: %+v", path, res)
		}
	}
	t.Run("apparmor", func(t *testing.T) {
		enabled, err := execResult(n, execTimeout, "cat", "/sys/module/apparmor/parameters/enabled")
		if err != nil || strings.TrimSpace(enabled.Stdout) != "Y" {
			t.Skipf("the lab's kernel has no AppArmor (enabled: %q, %v): Docker applies no profile, nothing to check", strings.TrimSpace(enabled.Stdout), err)
		}
		if label := strings.TrimSpace(n.MustExec(t, "cat", "/proc/1/attr/current")); label != "docker-default (enforce)" {
			t.Fatalf("the container's AppArmor label is %q, want Docker's default profile, enforced", label)
		}
	})
}

// checkContainerWorker checks the one worker on node n ran in the
// container's own namespaces, as its own unprivileged user, with no new
// privileges and only NET_ADMIN.
func checkContainerWorker(t *testing.T, n *lab.Node) {
	t.Helper()
	pid := strings.TrimSpace(n.MustExec(t, "pgrep", "-f", "^thinkpol worker"))
	if strings.Contains(pid, "\n") || pid == "" {
		t.Fatalf("worker processes: %q", pid)
	}
	w := procStatus(t, n, pid)
	uid := strconv.FormatUint(uint64(supervisor.DefaultUIDBase), 10)
	for _, k := range []string{"Uid", "Gid"} {
		if f := strings.Fields(w[k]); len(f) != 4 || f[0] != uid || f[1] != uid || f[2] != uid || f[3] != uid {
			t.Errorf("worker %s %q, want %s throughout", k, w[k], uid)
		}
	}
	if eff, _ := strconv.ParseUint(w["CapEff"], 16, 64); eff != capBits("NET_ADMIN") || w["NoNewPrivs"] != "1" || strings.TrimSpace(w["Groups"]) != "" {
		t.Errorf("worker CapEff %s, NoNewPrivs %s, Groups %q: want NET_ADMIN only, no new privileges, no groups", w["CapEff"], w["NoNewPrivs"], w["Groups"])
	}
	// The agent's /proc/<pid>/ns links don't read from an exec'd shell in
	// this container (it has no SYS_PTRACE): the worker's namespaces show
	// instead as its TUN among the container's links and a single NSpid
	// (no PID namespace of its own).
	if nspid := strings.Fields(w["NSpid"]); len(nspid) != 1 {
		t.Errorf("worker NSpid %q: a PID namespace of its own", w["NSpid"])
	}
	links := n.MustExec(t, "ip", "-o", "link", "show")
	if !strings.Contains(links, ": thinkpol0:") || strings.Contains(links, supervisor.LinkPrefix) {
		t.Errorf("want the worker's TUN in the container's namespace and no thinkpol veth:\n%s", links)
	}
}

// procStatus is /proc/<pid>/status on node n, by field.
func procStatus(t *testing.T, n *lab.Node, pid string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, line := range strings.Split(n.MustExec(t, "cat", "/proc/"+pid+"/status"), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			out[k] = strings.TrimSpace(v)
		}
	}
	return out
}

// transfer sends a MiB of random bytes over TCP from one device to the
// other's overlay address to, and checks they arrived whole.
func transfer(t *testing.T, from, to *lab.Node, addr fmt.Stringer) {
	t.Helper()
	const port = "9100"
	from.MustExec(t, "sh", "-c", "head -c 1048576 /dev/urandom > /tmp/sent")
	sent := strings.Fields(from.MustExec(t, "sha256sum", "/tmp/sent"))[0]
	recv := to.Start(t, "sh", "-c", `nc -l -s "$0" -p `+port+` > /tmp/got`, addr.String())
	lab.Eventually(t, 30*time.Second, func() error {
		_, err := execResult(from, 20*time.Second, "sh", "-c", `nc -N -w 10 "$0" `+port+` < /tmp/sent`, addr.String())
		return err
	})
	select {
	case <-recv.Done():
	case <-time.After(30 * time.Second):
		t.Fatalf("%s didn't finish receiving", to.Name)
	}
	if got := strings.Fields(to.MustExec(t, "sha256sum", "/tmp/got"))[0]; got != sent {
		t.Fatalf("%s -> %s over %s: received %s, sent %s", from.Name, to.Name, addr, got, sent)
	}
}

// TestContainerModeTellsTheHostsNetns checks container mode's tell for the
// host's network namespace (supervisor.InInitialNetns) against a real
// kernel, read-only: this process runs in the host's, as docker run
// --network host would put the server, and it answers yes; a container
// and a lab node, with networks of their own, answer no.
func TestContainerModeTellsTheHostsNetns(t *testing.T) {
	l := containerLab(t, lab.Upstream().WithConfined(lab.Server1).Only(lab.Router, lab.Server1, lab.DeviceA))
	if runtime.GOOS == "linux" && !supervisor.InInitialNetns() {
		t.Error("the host's network namespace is told as not the host's")
	}
	for _, name := range []string{lab.Server1, lab.DeviceA} {
		if got := strings.TrimSpace(l.Node(name).MustExec(t, "labctl", "netns")); got != "false" {
			t.Errorf("%s: labctl netns says %q, want false", name, got)
		}
	}
}
