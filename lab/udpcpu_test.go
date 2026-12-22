//go:build lab

package lab_test

import (
	"os"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestUDPRelayCPU measures what device-a → server-1 → device-b over udp costs each
// node: CPU per packet device-a sent, and the rate at which a node would fill a
// core, at 50 Mbit/s and at full rate, then the round trip on an idle link, and
// both on a link with delay, loss and a rate limit. It judges nothing: run it on
// two checkouts in turn (THINKPOL_LAB_UDPCPU=1) and compare.
func TestUDPRelayCPU(t *testing.T) {
	if os.Getenv("THINKPOL_LAB_UDPCPU") == "" {
		t.Skip("a measurement: THINKPOL_LAB_UDPCPU=1 runs it")
	}
	l := lab.Start(t, lab.Standard().WithConfined(lab.Server1).Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1))
	k := &coalesceLab{t: t, router: l.Node(lab.Router), relay: l.Node(lab.Server1), devA: l.Node(lab.DeviceA), devB: l.Node(lab.DeviceB)}
	space := newM0SpaceOn(t, k.router, k.relay, lab.NetRelay)
	envelope, version := space.build(t)
	k.version = version
	space.install(t, k.relay, "server-1", envelope)
	space.install(t, k.devA, "device-a", envelope)
	space.install(t, k.devB, "device-b", envelope)
	k.a4, _ = space.overlay(2)
	k.b4, _ = space.overlay(3)
	k.start("")
	t.Cleanup(k.stop)

	idle := func(link string) {
		if rtts := pings(k.devA, k.b4, 20*time.Second); len(rtts) > 0 {
			t.Logf("UDPCPU %s idle: ping median %v, p95 %v, %d answered", link, medianOf(rtts), rtts[len(rtts)*95/100], len(rtts))
		}
	}
	load := func(link, rate string, flags ...string) {
		const d = 20 * time.Second
		nodes := []*lab.Node{k.devA, k.relay, k.devB}
		before := writtenBy(t, k.devA)
		var ticks [3]int64
		for i, n := range nodes {
			ticks[i] = cpuTicks(n)
		}
		rtts := make(chan []time.Duration, 1)
		go func() { rtts <- pings(k.devA, k.b4, d-2*time.Second) }()
		c := k.iperf(k.devA, k.devB, k.b4, d, flags...)
		var us, core [3]float64
		packets := float64(writtenBy(t, k.devA).since(before).packets)
		for i, n := range nodes {
			cpu := float64(cpuTicks(n)-ticks[i]) / 100 // USER_HZ
			us[i] = cpu * 1e6 / packets
			core[i] = c.mbit * d.Seconds() / cpu
		}
		t.Logf("UDPCPU %s %s: %.1f Mbit/s; sender, relay, receiver: %.1f µs/packet, %.0f Mbit/s per core; ping median %v",
			link, rate, c.mbit, us, core, medianOf(<-rtts))
	}
	k.iperf(k.devA, k.devB, k.b4, 4*time.Second) // sessions and the rate estimate
	idle("LAN")
	load("LAN", "50M", "-b", "50M")
	load("LAN", "full")
	devices, relays := k.router.Interface(lab.NetDevices), k.router.Interface(lab.NetRelay)
	shapeLink(t, k.router, []string{devices, relays}, 30, 40*time.Millisecond)
	for _, i := range []string{devices, relays} {
		k.router.MustExec(t, "tc", "qdisc", "change", "dev", i, "root", "netem", "delay", "20ms", "rate", "30mbit", "loss", "0.2%", "limit", "400")
	}
	idle("30M/40ms/0.2%")
	load("30M/40ms/0.2%", "full")
}
