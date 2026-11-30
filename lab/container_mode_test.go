//go:build lab

package lab_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// workerUID is the supervisor's DefaultUIDBase: the one worker's user in
// container mode.
const workerUID = "2000300000"

// confinedCaps is lab.ConfinedCaps as a capability mask: NET_ADMIN (12),
// SETUID (7), SETGID (6), KILL (5).
const confinedCaps = uint64(1)<<12 | uint64(1)<<7 | uint64(1)<<6 | uint64(1)<<5

// TestRelayInAPlainContainer runs server-1 in container mode in a container
// started with the runbook's run line (lab.NodeSpec.Confined: every
// capability dropped but lab.ConfinedCaps, no new privileges, Docker's
// default AppArmor and seccomp profiles, a read-only root and /proc/sys),
// and device-a and device-b link through it over reality: a ping each way
// and a TCP transfer device to device, relayed by its worker.
func TestRelayInAPlainContainer(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, lab.Upstream().Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1, lab.Camouflage).With(
		lab.NodeSpec{Name: lab.Server1, Networks: []string{lab.NetServers}, Gateway: lab.Router, Confined: true},
	))
	server, devA, devB := l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB)

	// The container is what the run line says, before anything runs in it.
	st := procStatus(t, server, "1")
	if bnd, _ := strconv.ParseUint(st["CapBnd"], 16, 64); bnd != confinedCaps {
		t.Fatalf("the container's bounding set is %s, want %016x (NET_ADMIN, SETUID, SETGID, KILL)", st["CapBnd"], confinedCaps)
	}
	if st["NoNewPrivs"] != "1" || st["Seccomp"] != "2" {
		t.Fatalf("NoNewPrivs %q, Seccomp %q: want no new privileges and a seccomp filter", st["NoNewPrivs"], st["Seccomp"])
	}
	for _, path := range []string{"/proc/sys/net/ipv4/ip_forward", "/proc/sys/net/ipv6/conf/default/accept_ra", "/usr/local/written"} {
		if res, err := execResult(server, execTimeout, "sh", "-c", `echo 1 > "$0"`, path); err == nil {
			t.Fatalf("%s is writable: %+v", path, res)
		}
	}

	camouflage := lab.StartCamouflage(t, l)
	space := newM0Space(t, l.Node(lab.Router), server)
	space.spec = "/src/lab/maps/reality.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
	envelope, version := space.build(t)
	nodes := map[string]*lab.Node{"server-1": server, "device-a": devA, "device-b": devB}
	for name, n := range nodes {
		space.install(t, n, name, envelope)
	}
	server.WriteFile(t, stateDir+"/node.json", []byte(`{"mode": "server", "isolation": "container"}`+"\n"))
	server.MustExec(t, "chmod", "600", stateDir+"/node.json")

	up := startUp(t, server)
	waitStatus(t, server, inMode("server"), mapApplied(version))
	waitLog(t, up, workerApplied(version))
	startUp(t, devA)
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

	// The worker ran in the container's own namespaces, as its own
	// unprivileged user, with no_new_privs and only NET_ADMIN.
	pid := strings.TrimSpace(server.MustExec(t, "pgrep", "-f", "^thinkpol worker"))
	if strings.Contains(pid, "\n") || pid == "" {
		t.Fatalf("worker processes: %q", pid)
	}
	w := procStatus(t, server, pid)
	for _, k := range []string{"Uid", "Gid"} {
		if f := strings.Fields(w[k]); len(f) != 4 || f[0] != workerUID || f[1] != workerUID || f[2] != workerUID || f[3] != workerUID {
			t.Errorf("worker %s %q, want %s throughout", k, w[k], workerUID)
		}
	}
	if eff, _ := strconv.ParseUint(w["CapEff"], 16, 64); eff != uint64(1)<<12 || w["NoNewPrivs"] != "1" || strings.TrimSpace(w["Groups"]) != "" {
		t.Errorf("worker CapEff %s, NoNewPrivs %s, Groups %q: want NET_ADMIN only, no new privileges, no groups", w["CapEff"], w["NoNewPrivs"], w["Groups"])
	}
	// Another user's /proc/<pid>/ns can't be read without SYS_PTRACE: the
	// worker's own namespaces show instead as its TUN among the
	// container's links and a single NSpid (no PID namespace of its own).
	if nspid := strings.Fields(w["NSpid"]); len(nspid) != 1 {
		t.Errorf("worker NSpid %q: a PID namespace of its own", w["NSpid"])
	}
	links := server.MustExec(t, "ip", "-o", "link", "show")
	if !strings.Contains(links, ": thinkpol0:") || strings.Contains(links, "tp-space") {
		t.Errorf("want the worker's TUN in the container's namespace and no veth:\n%s", links)
	}
	supervisorPID := strings.TrimSpace(server.MustExec(t, "pgrep", "-f", "^thinkpol up"))
	for _, ns := range []string{"net", "mnt", "pid", "user"} {
		if got, want := server.MustExec(t, "readlink", "/proc/"+supervisorPID+"/ns/"+ns), server.MustExec(t, "readlink", "/proc/1/ns/"+ns); got != want {
			t.Errorf("the supervisor's %s namespace %s isn't the container's %s", ns, got, want)
		}
	}
	server.MustExec(t, "nft", "list", "chain", "inet", "thinkpol-supervisor", "worker_out")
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
