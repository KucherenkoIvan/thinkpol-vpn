//go:build lab

package lab_test

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestTP354Relay is TP-354's measurement: one TCP transfer between two devices
// through a relay over udp, and what the relay's kernel dropped meanwhile.
func TestTP354Relay(t *testing.T) {
	if os.Getenv("THINKPOL_LAB_PERF") == "" {
		t.Skip("a measurement")
	}
	l := lab.Start(t, twoDeviceTopology.WithConfined(lab.Server1).WithCleanLinks("shapes the router itself"))
	k := &coalesceLab{t: t, router: l.Node(lab.Router), relay: l.Node(lab.Server1), devA: l.Node(lab.DeviceA), devB: l.Node(lab.DeviceB)}
	space := newM0SpaceOn(t, k.router, k.relay, lab.NetRelay)
	envelope, version := space.build(t)
	space.install(t, k.relay, "server-1", envelope)
	space.install(t, k.devA, "device-a", envelope)
	space.install(t, k.devB, "device-b", envelope)
	k.a4, _ = space.overlay(2)
	k.b4, _ = space.overlay(3)
	shapeLink(t, k.router, []string{k.router.Interface(lab.NetDevices), k.router.Interface(lab.NetRelay)}, 400, 20*time.Millisecond)
	configure(t, k.relay, containerIsolation)
	relay := k.relay.Start(t, append([]string{"taskset", "-c", "0,1"}, upCommand(nil)...)...)
	waitStatus(t, k.relay, inMode("server"), mapApplied(version))
	waitLog(t, relay, workerApplied(version))
	startUp(t, k.devA)
	startUp(t, k.devB)
	waitStatus(t, k.devA, mapApplied(version), linkUp)
	waitStatus(t, k.devB, mapApplied(version), linkUp)
	ping(t, k.devA, k.b4)
	for range 3 {
		in, rcv, snd := udpErrors(t, k.relay)
		c := k.iperf(k.devA, k.devB, k.b4, 10*time.Second)
		in2, rcv2, snd2 := udpErrors(t, k.relay)
		t.Logf("TP354 %.1f Mbit/s, %d resent; relay read %d datagrams, RcvbufErrors %d, SndbufErrors %d", c.mbit, c.resent, in2-in, rcv2-rcv, snd2-snd)
	}
	t.Logf("TP354 sockets\n%s", k.relay.MustExec(t, "ss", "-uanm"))
	t.Logf("TP354 status\n%s", k.relay.MustExec(t, "thinkpol", "status"))
}

func udpErrors(t *testing.T, n *lab.Node) (in, rcv, snd int) {
	t.Helper()
	var names []string
	for line := range strings.Lines(n.MustExec(t, "cat", "/proc/net/snmp", "/proc/net/snmp6")) {
		f := strings.Fields(line)
		add := func(name, v string) {
			i, _ := strconv.Atoi(v)
			switch strings.TrimPrefix(name, "Udp6") {
			case "InDatagrams":
				in += i
			case "RcvbufErrors":
				rcv += i
			case "SndbufErrors":
				snd += i
			}
		}
		if len(f) == 2 && strings.HasPrefix(f[0], "Udp6") {
			add(f[0], f[1])
		}
		if len(f) == 0 || f[0] != "Udp:" {
			continue
		}
		if names == nil {
			names = f
			continue
		}
		for i := range f {
			add(names[i], f[i])
		}
	}
	return in, rcv, snd
}
