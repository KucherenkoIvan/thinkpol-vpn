//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// What a gate that stopped answering costs what goes through it: the question it leaves
// unanswered (up to 5 s to the next, 5 s to answer it, noticed with the one after), the next
// one's start, and the link's own way back.
const frozenGateBound = 25 * time.Second

// TestLinksOutliveTheGate: device-a's reality link and device-b's udp link to server-1
// carry pings, over links with delay, loss and a rate limit, while strangers send the
// server junk and its gate is killed and frozen. device-a keeps the very connection it
// had and misses nothing; device-b is back once the next gate runs. The worker stays.
func TestLinksOutliveTheGate(t *testing.T) {
	t.Parallel()
	for _, isolation := range []string{"supervisor", "container"} {
		t.Run(isolation, func(t *testing.T) {
			t.Parallel()
			topo, network := lab.Upstream(), lab.NetServers
			if isolation == "container" {
				topo, network = topo.WithConfined(lab.Server1), lab.NetRelay
			}
			l := lab.Start(t, topo.Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1, lab.Camouflage))
			server, devA, devB := l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB)
			camouflage := lab.StartCamouflage(t, l)
			space := newM0SpaceOn(t, l.Node(lab.Router), server, network)
			space.spec = "/src/lab/maps/fallback.yaml"
			space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
			envelope, version := space.build(t)
			for n, name := range map[*lab.Node]string{server: "server-1", devA: "device-a", devB: "device-b"} {
				space.install(t, n, name, envelope)
			}
			configure(t, server, fmt.Sprintf(`{"isolation": %q}`, isolation))
			writePrivate(t, devB, configPath, []byte(`{"mode": "tunnel", "transports": {"udp": {}}}`))
			startUp(t, server)
			waitStatus(t, server, mapApplied(version))
			waitLog(t, followLog(t, server), workerApplied(version))
			startUp(t, devA)
			startUp(t, devB)
			waitStatus(t, devA, activeLink("reality"), linksTo(1))
			waitStatus(t, devB, activeLink("udp"))
			target, _ := space.overlay(1)
			ping(t, devA, target)
			ping(t, devB, target)
			worker := server.MustExec(t, "pgrep", "-f", "^thinkpol worker")
			gateTroubles(t, l.Node(lab.Router), server, server.IPv4(network), devA, devB, target)
			if now := server.MustExec(t, "pgrep", "-f", "^thinkpol worker"); now != worker {
				t.Errorf("the worker is %s, was %s", now, worker)
			}
		})
	}
}

// gateTroubles has strangers send host, at its address at, junk, and its gate killed and
// frozen, while two nodes ping target through it: byReality keeps the very connection it
// had and misses nothing, byUDP is back once the next gate runs.
func gateTroubles(t *testing.T, stranger, host *lab.Node, at netip.Addr, byReality, byUDP *lab.Node, target netip.Addr) {
	t.Helper()
	connection := reality443Ports(t, byReality)
	for _, c := range []struct {
		what         string
		do           func()
		reality, udp time.Duration // the longest silence each may see
		nextGate     bool
	}{
		{"fed junk", func() { sendJunk(t, stranger, at) }, 3 * time.Second, 3 * time.Second, false},
		{"killed", func() { host.MustExec(t, "pkill", "-KILL", "-f", "^thinkpol gate") }, 3 * time.Second, 15 * time.Second, true},
		{"frozen", func() { host.MustExec(t, "pkill", "-STOP", "-f", "^thinkpol gate") }, 3 * time.Second, frozenGateBound, true},
	} {
		gate := host.MustExec(t, "pgrep", "-f", "^thinkpol gate")
		overReality, overUDP := pingThrough(t, byReality, target), pingThrough(t, byUDP, target)
		c.do()
		if c.nextGate {
			lab.Eventually(t, frozenGateBound, func() error {
				res, err := execResult(host, execTimeout, "pgrep", "-f", "^thinkpol gate")
				if err != nil || res.Stdout == gate {
					return fmt.Errorf("gate %q, was %q (%w)", res.Stdout, gate, err)
				}
				return nil
			})
		} else if now := host.MustExec(t, "pgrep", "-f", "^thinkpol gate"); now != gate {
			t.Errorf("%s: another gate, %s, was %s", c.what, now, gate)
		}
		ping(t, byUDP, target)
		silentReality, silentUDP := overReality(), overUDP()
		t.Logf("the gate %s: %s (reality) heard nothing for %v at most, %s (udp) for %v", c.what, byReality.Name, silentReality, byUDP.Name, silentUDP)
		if silentReality > c.reality {
			t.Errorf("%s: %s heard nothing for %v, want at most %v", c.what, byReality.Name, silentReality, c.reality)
		}
		if silentUDP > c.udp {
			t.Errorf("%s: %s heard nothing for %v, want at most %v", c.what, byUDP.Name, silentUDP, c.udp)
		}
	}
	if now := reality443Ports(t, byReality); !slices.Equal(now, connection) {
		t.Errorf("%s's reality connection %v, was %v", byReality.Name, now, connection)
	}
}

// sendJunk has a stranger send the server's ports random bytes: 2000 datagrams and 50
// connections.
func sendJunk(t *testing.T, from *lab.Node, to netip.Addr) {
	t.Helper()
	from.MustExec(t, "bash", "-c", fmt.Sprintf(`exec 3>/dev/udp/%[1]s/4500
		for i in $(seq 2000); do head -c $((1 + RANDOM %% 1400)) /dev/urandom >&3; done
		for i in $(seq 50); do head -c $((1 + RANDOM %% 4000)) /dev/urandom | nc -w 1 %[1]s 443 >/dev/null & done
		wait`, to))
}

var pingAt = regexp.MustCompile(`(?m)^\[(\d+\.\d+)\] \d+ bytes from`)

// pingThrough pings to from n ten times a second until the func it returns is called,
// which returns the longest time without an answer.
func pingThrough(t *testing.T, n *lab.Node, to netip.Addr) func() time.Duration {
	t.Helper()
	p := n.Start(t, "ping", "-n", "-D", "-i", "0.1", to.String())
	lab.Eventually(t, 10*time.Second, func() error {
		if !pingAt.MatchString(p.Output()) {
			return fmt.Errorf("no answer yet: %s", p.Output())
		}
		return nil
	})
	return func() time.Duration {
		_ = p.Stop()
		var last, longest float64
		for _, m := range pingAt.FindAllStringSubmatch(p.Output(), -1) {
			at, err := strconv.ParseFloat(m[1], 64)
			if err != nil {
				t.Fatal(err)
			}
			if last > 0 {
				longest = max(longest, at-last)
			}
			last = at
		}
		if last == 0 || strings.Contains(p.Output(), "unknown") {
			t.Fatalf("ping: %s", p.Output())
		}
		return time.Duration(longest * float64(time.Second)).Round(time.Millisecond)
	}
}
