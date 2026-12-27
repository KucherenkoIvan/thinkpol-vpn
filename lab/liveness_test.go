//go:build lab

package lab_test

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/device"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// Path liveness on real links (docs/design/path-liveness.md): device-a's
// link to server-1 over reality and over udp, through the router, where a
// capture watches it, a blackhole cuts it and netem blacks it out.

// probeFrame is the size of path's probes, replies and close notices
// (docs/design/path-liveness.md, "Acks in the frames").
const probeFrame = 26

// Liveness bounds from the design, at the transports' defaults (no delay
// shaping: D = 0 on both, path's doc).
const (
	// busyBound is how soon after its last answer a link under traffic is
	// found dead: S + R + T at their tops, 1.5 + 1 + 2 s.
	busyBound = 4500 * time.Millisecond
	// loadSlack is what a loaded lab machine may add to a timer: the
	// design's bounds are the rules', a node held up fires late.
	loadSlack = 1500 * time.Millisecond
	// labTrip is a generous one-way trip through the lab's router: what a
	// close notice adds.
	labTrip = 100 * time.Millisecond
)

// wgRetry is how long after its last data WireGuard sends a handshake
// initiation when nothing has come back since: KEEPALIVE_TIMEOUT +
// REKEY_TIMEOUT and the top of its jitter, at the lab's timer scale
// (15.3 s at real time, 1.5 s at the default ÷10).
func wgRetry() time.Duration {
	return (device.KeepaliveTimeout + device.RekeyTimeout + device.RekeyTimeoutJitterMaxMs*time.Millisecond) / time.Duration(wgTimerScale)
}

// idleRange is I's range per transport, and idleBound how soon a dead idle
// link is found: I's top and T (2 s).
var (
	idleRange = map[string][2]time.Duration{"reality": {8 * time.Second, 24 * time.Second}, "udp": {5 * time.Second, 14 * time.Second}}
	idleBound = map[string]time.Duration{"reality": 26 * time.Second, "udp": 16 * time.Second}
)

// idleIntervals is how many idle intervals TestIdleLinksProbeWithinTheirRange
// reads per transport. That they are drawn at random is the path
// package's to check.
const idleIntervals = 3

// livenessLink is device-a's link to server-1 over one transport, up.
type livenessLink struct {
	transport           string
	l                   *lab.Lab
	space               *m0Space
	dev, server, router *lab.Node
	devUp, serverUp     *lab.Process
	target              netip.Addr // server-1's overlay IPv4 address
	// capture holds what crossed the router between device-a and
	// server-1, each packet as it left the router, from before the link
	// came up: on udp only probe-sized datagrams (probesOnly), else every
	// packet of the link (few enough only while it idles: the capture's
	// ring holds about 500); nil when not captured.
	capture *lab.Capture
}

// What upLink captures.
const (
	captureNone = iota
	probesOnly
	everyPacket
)

// upLink brings device-a's link to server-1 up over transport, reality
// (lab/maps/reality.yaml, a lab with the camouflage site) or udp
// (lab/maps/m0.yaml). The capture starts before device-a does, so it
// holds the link's first frames. The links are clean for the reason clean,
// if there is one. The agents get env (NAME=value) too.
func upLink(t *testing.T, transport, clean string, capture int, env ...string) *livenessLink {
	t.Helper()
	var l *lab.Lab
	if transport == "reality" {
		l = lab.Start(t, camouflageTopology.WithCleanLinks(clean))
	} else {
		l = lab.Start(t, tunnelTopology.WithCleanLinks(clean))
	}
	k := &livenessLink{transport: transport, l: l, dev: l.Node(lab.DeviceA), server: l.Node(lab.Server1), router: l.Node(lab.Router)}
	space := newM0Space(t, k.router, k.server)
	k.space = space
	if transport == "reality" {
		camouflage := lab.StartCamouflage(t, l)
		space.spec = "/src/lab/maps/reality.yaml"
		space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
	}
	envelope, version := space.build(t)
	space.install(t, k.dev, "device-a", envelope)
	space.install(t, k.server, "server-1", envelope)
	k.serverUp = k.server.Start(t, upCommand(env)...)
	waitStatusFor(t, k.server, 60*time.Second, nil, mapApplied(version))
	proto, port := k.wire()
	devs := []string{k.dev.IPv4(lab.NetDevices).String(), k.dev.IPv6(lab.NetDevices).String()}
	filter := fmt.Sprintf("outbound and %s port %d and (host %s or host %s)", proto, port, devs[0], devs[1])
	switch capture {
	case probesOnly:
		// The IP packet's length: IPv4's total, IPv6's payload.
		n := probeFrame + udp.Overhead + 8
		k.capture = k.router.Capture(t, fmt.Sprintf("%s and (ip[2:2] = %d or ip6[4:2] = %d)", filter, 20+n, n))
	case everyPacket:
		k.capture = k.router.Capture(t, filter)
	}
	k.devUp = k.dev.Start(t, upCommand(env)...)
	waitStatus(t, k.dev, linkUp)
	k.target, _ = space.overlay(1)
	return k
}

// wire is the protocol and server-1's port the link runs over.
func (k *livenessLink) wire() (proto string, port int) {
	if k.transport == "reality" {
		return "tcp", 443
	}
	return "udp", 4500
}

// captureServerSends captures, on the router, what server-1 sends towards
// device-a from now on, before the router's blackhole can drop it.
func (k *livenessLink) captureServerSends(t *testing.T) *lab.Capture {
	t.Helper()
	proto, port := k.wire()
	return k.router.Capture(t, fmt.Sprintf("inbound and %s src port %d and (src host %s or src host %s)",
		proto, port, k.server.IPv4(lab.NetServers), k.server.IPv6(lab.NetServers)))
}

// sentAfter describes the packets carrying frames that a capture saw from
// cut on: each one's time after the cut and payload size, and on TCP how
// many of its bytes no packet before it carried (the rest a
// retransmission of what was sent already: a stalled stream's new frames
// wait behind it, unseen).
func sentAfter(packets []lab.Packet, cut time.Time) string {
	var out []string
	var end uint32 // the end of the TCP sequence space seen so far
	seen := false
	for _, p := range packets {
		if !carrying(p) {
			continue
		}
		fresh := -1
		if seq, ok := tcpSeq(p); ok {
			e := seq + uint32(len(p.Payload))
			switch {
			case !seen:
				fresh = len(p.Payload)
			case int32(e-end) > 0:
				fresh = min(int(e-end), len(p.Payload))
			default:
				fresh = 0
			}
			if !seen || int32(e-end) > 0 {
				end, seen = e, true
			}
		}
		if p.Time.Before(cut) {
			continue
		}
		s := fmt.Sprintf("+%v %d B", p.Time.Sub(cut).Round(time.Millisecond), len(p.Payload))
		if fresh >= 0 {
			s += fmt.Sprintf(" (%d new)", fresh)
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return "nothing"
	}
	return strings.Join(out, ", ")
}

// tcpSeq is a captured TCP segment's sequence number.
func tcpSeq(p lab.Packet) (uint32, bool) {
	if p.Proto != 6 || len(p.IP) == 0 {
		return 0, false
	}
	off := 40 // IPv6, which the lab's links send without extension headers
	if p.IP[0]>>4 == 4 {
		off = int(p.IP[0]&0x0f) * 4
	}
	if len(p.IP) < off+8 {
		return 0, false
	}
	return binary.BigEndian.Uint32(p.IP[off+4:]), true
}

// counters reads device-a's control counters: liveness's own frames
// (probes, replies, close notices) it wrote and read.
func (k *livenessLink) counters(t *testing.T) (sent, read uint64) {
	t.Helper()
	st, err := readStatus(k.dev, pollTimeout)
	if err != nil {
		t.Fatal(err)
	}
	sent, ok1 := st.counter("path.control_sent")
	read, ok2 := st.counter("path.control_received")
	if !ok1 || !ok2 {
		t.Fatalf("device-a's status has no control counters:\n%s", st.raw)
	}
	return sent, read
}

// pathSentIn is how many packets device-a's path sent over d, which has to
// pass: the count is what is judged.
func (k *livenessLink) pathSentIn(t *testing.T, d time.Duration) uint64 {
	t.Helper()
	read := func() uint64 {
		st, err := readStatus(k.dev, pollTimeout)
		if err != nil {
			t.Fatal(err)
		}
		n, ok := st.counter("path.sent")
		if !ok {
			t.Fatalf("device-a's status has no path.sent:\n%s", st.raw)
		}
		return n
	}
	before := read()
	time.Sleep(d) //nolint:forbidigo // a rate is over a stretch of time
	return read() - before
}

// carrying says whether a captured packet carries a frame: a udp datagram,
// or a TCP segment with data.
func carrying(p lab.Packet) bool { return len(p.Payload) > 0 }

// probeSized says whether a captured udp datagram is the size of a path
// probe, a reply or a close notice. No packet frame is that small: a WireGuard
// message is 32 bytes or more.
func probeSized(p lab.Packet) bool { return len(p.Payload) == probeFrame+udp.Overhead }

// pingFor pings server-1's overlay address from device-a every 20 ms for
// d, in the background; the returned func waits for it and says how many
// came back of how many.
func (k *livenessLink) pingFor(t *testing.T, d time.Duration) func() (sent, got int) {
	t.Helper()
	done := make(chan [2]int, 1)
	go func() {
		res, _ := execResult(k.dev, d+30*time.Second, "ping", "-i", "0.02", "-W", "1", "-w", fmt.Sprint(int(d/time.Second)), k.target.String())
		sent, got, _ := pingReceived(res.Stdout)
		done <- [2]int{sent, got}
	}()
	return func() (int, int) {
		r := <-done
		return r[0], r[1]
	}
}

// blackhole drops what the router forwards between device-a and server-1:
// both ways, or only from server-1 to device-a. The returned func lifts
// it.
func (k *livenessLink) blackhole(t *testing.T, bothWays bool) func() {
	t.Helper()
	d4, d6 := k.dev.IPv4(lab.NetDevices), k.dev.IPv6(lab.NetDevices)
	s4, s6 := k.server.IPv4(lab.NetServers), k.server.IPv6(lab.NetServers)
	rules := fmt.Sprintf("ip saddr %s ip daddr %s drop\n\t\tip6 saddr %s ip6 daddr %s drop\n", s4, d4, s6, d6)
	if bothWays {
		rules += fmt.Sprintf("\t\tip saddr %s ip daddr %s drop\n\t\tip6 saddr %s ip6 daddr %s drop\n", d4, s4, d6, s6)
	}
	k.router.WriteFile(t, "/tmp/blackhole.nft", []byte("table inet blackhole {\n\tchain forward {\n\t\ttype filter hook forward priority -10; policy accept;\n\t\t"+rules+"\t}\n}\n"))
	k.router.MustExec(t, "nft", "-f", "/tmp/blackhole.nft")
	return func() { k.router.MustExec(t, "nft", "delete", "table", "inet", "blackhole") }
}

// blackout is how long blackoutRiddenOut's lasts: a 1.4 s one may close a
// link by right.
const blackout = time.Second

// linkClosed matches a node's log line for a link it closed, with how
// long before the close its last answer came and why.
var linkClosed = regexp.MustCompile(`msg="link closed" .*?reason="([^"]*)".* last_answer=(\S+).*`)

// closed waits up to within for p's log, past offset from, to say the
// link closed, and returns how long after its last answer and why. It logs
// the line whole: what it says of the writer and the rules names the cause
// of a late close.
func closed(t *testing.T, p *lab.Process, name string, from int, within time.Duration) (time.Duration, string) {
	t.Helper()
	var m []string
	lab.Eventually(t, within, func() error {
		m = linkClosed.FindStringSubmatch(p.Output()[from:])
		if m == nil {
			return fmt.Errorf("%s hasn't closed its link", name)
		}
		return nil
	})
	t.Logf("%s: %s", name, m[0])
	d, err := time.ParseDuration(m[2])
	if err != nil {
		t.Fatalf("%s's link closed with last_answer=%q: %v", name, m[2], err)
	}
	return d, m[1]
}

// TestLinksUnderTraffic: device-a's link to server-1 while data flows, over
// reality and over udp, one lab each, in turn:
//   - no probes (busyLinksSendNoProbes): under pings both ways, no probe,
//     reply or notice either way;
//   - on reality, a 1 s blackout ridden out (blackoutRiddenOut);
//   - dead both ways (deadBothWays): a blackhole under the pings, found
//     within the busy bound by device-a, and by server-1 within the bound
//     for an end that sends nothing of its own after the cut
//     (serverBoundBothWays);
//   - dead one way (deadOneWay): a blackhole from server-1 under a
//     one-way stream from device-a, found within the busy bound by
//     device-a and by server-1, the receive-only end, on udp (by
//     device-a's close notice), within the idle bound on reality (owner,
//     2026-11-22: the notice waits behind the stalled stream there).
func TestLinksUnderTraffic(t *testing.T) {
	t.Parallel()
	for _, transport := range []string{"reality", "udp"} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			capture, clean := captureNone, "a retransmission lost after the blackout closes a link by right"
			if transport == "udp" {
				capture, clean = probesOnly, ""
			}
			k := upLink(t, transport, clean, capture)
			busyLinksSendNoProbes(t, k)
			if transport == "reality" {
				blackoutRiddenOut(t, k)
			}
			deadBothWays(t, k)
			deadOneWay(t, k)
		})
	}
}

// TestLinksStayUpAtProductionTimings: device-a's link to server-1, over
// reality and over udp, under steady traffic both ways, with the thinkpol
// members run: WireGuard's timers at their real length, not sped up as in
// every other lab test. Through a rekey (120 s into a session) neither end
// closes its link or replaces it, and the traffic goes on.
func TestLinksStayUpAtProductionTimings(t *testing.T) {
	t.Parallel()
	for _, transport := range []string{"reality", "udp"} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			k := upLink(t, transport, "", captureNone, "PATH="+lab.RealTimersDir+":/usr/sbin:/usr/bin:/sbin:/bin")
			ping(t, k.dev, k.target)
			devFrom, serverFrom := len(k.devUp.Output()), len(k.serverUp.Output())
			first := lastHandshake(k.dev)
			sent, got := k.pingFor(t, 130*time.Second)()
			st, err := readStatus(k.dev, pollTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := lastHandshake(k.dev)
			t.Logf("%d of %d pings came back; handshakes at %v and %v", got, sent, first, last)
			for name, out := range map[string]string{"device-a": k.devUp.Output()[devFrom:], "server-1": k.serverUp.Output()[serverFrom:]} {
				if m := linkClosed.FindString(out); m != "" {
					t.Errorf("%s closed its link: %s", name, m)
				}
			}
			if n := st.DataPlane.Neighbors; len(n) != 1 || n[0].Redials != "0" {
				t.Errorf("device-a's link was replaced: %+v", n)
			}
			if d := last.Sub(first); d < 100*time.Second || d > 130*time.Second {
				t.Errorf("WireGuard rekeyed %v after the session began, want about 120 s", d)
			}
			if got < sent*9/10 {
				t.Errorf("%d of %d pings came back", got, sent)
			}
		})
	}
}

// busyLinksSendNoProbes: while data flows both ways (pings every 20 ms),
// device-a and server-1 send no probes, replies or notices: on udp no
// probe-sized datagram crosses the router, and on both transports
// device-a's control counters stand still. The capture and the counters
// see the probes that brought the link up, so they count what they
// should.
func busyLinksSendNoProbes(t *testing.T, k *livenessLink) {
	t.Helper()
	sent0, read0 := k.counters(t)
	if sent0 == 0 || read0 == 0 {
		t.Fatalf("device-a counted %d control frames sent and %d read bringing its link up, want some of each", sent0, read0)
	}
	wait := k.pingFor(t, 9*time.Second)
	// The window opens once the pings have run for 2 s and closes 1 s
	// before they end: the busy rules hold within it, from the first
	// answered ping on.
	time.Sleep(2 * time.Second) //nolint:forbidigo // the window is a stretch of time
	from := time.Now()
	sentA, readA := k.counters(t)
	time.Sleep(6 * time.Second) //nolint:forbidigo // the window is a stretch of time
	sentB, readB := k.counters(t)
	to := time.Now()
	sent, got := wait()
	if sent == 0 || got < sent*9/10 {
		t.Fatalf("the pings didn't cross: %d of %d came back", got, sent)
	}
	t.Logf("%s: %d of %d pings came back; device-a's control counters %d sent and %d read before the pings, %d and %d after 2 s, %d and %d after 8 s",
		k.transport, got, sent, sent0, read0, sentA, readA, sentB, readB)
	if sentB != sentA || readB != readA {
		t.Errorf("%s under two-way traffic: device-a wrote %d probes, replies or notices and read %d in %v", k.transport, sentB-sentA, readB-readA, to.Sub(from).Round(time.Millisecond))
	}
	if k.transport != "udp" {
		return
	}
	var before, within int
	for _, p := range k.capture.Packets() {
		if !probeSized(p) {
			continue
		}
		switch {
		case p.Time.Before(from):
			before++
		case !p.Time.After(to):
			within++
		}
	}
	t.Logf("udp: %d probe-sized datagrams crossed the router before the window, %d within it", before, within)
	if before == 0 {
		t.Errorf("no probe-sized datagram crossed the router before the window: the capture doesn't see probes, its zero says nothing")
	}
	if within != 0 {
		t.Errorf("%d probe-sized datagrams crossed the router under two-way traffic", within)
	}
}

// blackoutRiddenOut: under pings, the router drops everything between
// device-a and server-1 for 1 s, both ways; TCP retransmits once it lifts,
// well within the busy rules' S + R + T, so neither end closes its link
// and the pings come back. The kernel times it, by a set element's
// timeout, so a loaded machine can't stretch it.
func blackoutRiddenOut(t *testing.T, k *livenessLink) {
	t.Helper()
	wait := k.pingFor(t, 8*time.Second)
	time.Sleep(3 * time.Second) //nolint:forbidigo // the link has been busy for a while
	devFrom, serverFrom := len(k.devUp.Output()), len(k.serverUp.Output())
	k.router.MustExec(t, "nft", fmt.Sprintf(`add table inet blackout
add set inet blackout on { type mark; flags timeout; }
add chain inet blackout forward { type filter hook forward priority -10; }
add rule inet blackout forward meta mark @on counter drop
add element inet blackout on { 0 timeout %v }`, blackout))
	sent, got := wait()
	dropped := k.router.MustExec(t, "nft", "list", "chain", "inet", "blackout", "forward")
	for name, out := range map[string]string{"device-a": k.devUp.Output()[devFrom:], "server-1": k.serverUp.Output()[serverFrom:]} {
		if m := linkClosed.FindStringSubmatch(out); m != nil {
			t.Errorf("%s, a %v blackout under pings: %s closed its link (%q, last answer %s before)", k.transport, blackout, name, m[1], m[2])
		}
	}
	t.Logf("%s, a %v blackout under pings: %d of %d pings came back", k.transport, blackout, got, sent)
	if strings.Contains(dropped, "packets 0 ") {
		t.Errorf("the blackout dropped nothing:\n%s", dropped)
	}
	if sent == 0 || got < sent*3/4 {
		t.Errorf("%s, a %v blackout under pings: %d of %d pings came back, want the blackout lost at most", k.transport, blackout, got, sent)
	}
}

// deadBothWays: a blackhole both ways under the pings. device-a, still
// sending pings, finds the link dead within the busy bound of its last
// answer (S + R + T, 4.5 s). server-1 only answered the pings: once they
// stop it sends nothing of its own, so it has serverBoundBothWays. What server-1 sent after the cut is logged.
func deadBothWays(t *testing.T, k *livenessLink) {
	t.Helper()
	wait := k.pingFor(t, 14*time.Second)
	time.Sleep(3 * time.Second) //nolint:forbidigo // the link has been busy for a while
	// Not in the middle of a rekey: a handshake message server-1 read last
	// stops WireGuard's retry timer, and only the idle bound is left.
	lab.Eventually(t, 30*time.Second, func() error {
		if age := time.Since(lastHandshake(k.dev)); age < time.Second || age > rekeyAfter()-2*time.Second {
			return fmt.Errorf("the last handshake is %v old, a rekey every %v", age, rekeyAfter())
		}
		return nil
	})
	sends := k.captureServerSends(t)
	devFrom, serverFrom := len(k.devUp.Output()), len(k.serverUp.Output())
	cut := time.Now()
	lift := k.blackhole(t, true)
	// Stamped once nft returns: replies to pings that crossed before the
	// rule took hold are not server-1's own.
	inForce := time.Now()
	devAfter, devWhy := closed(t, k.devUp, "device-a", devFrom, busyBound+10*time.Second)
	devSeen := time.Since(cut)
	serverBound := serverBoundBothWays(k.transport)
	serverAfter, serverWhy := closed(t, k.serverUp, "server-1", serverFrom, serverBound+loadSlack+10*time.Second)
	t.Logf("%s, cut both ways under pings: device-a closed its link %v after its last answer (%q), seen %v after the cut; server-1 %v after its last answer (%q), seen %v after the cut",
		k.transport, devAfter, devWhy, devSeen.Round(time.Millisecond), serverAfter, serverWhy, time.Since(cut).Round(time.Millisecond))
	t.Logf("%s, cut both ways: what server-1 sent once the blackhole was in force, %v after the cut: %s", k.transport, inForce.Sub(cut).Round(time.Millisecond), sentAfter(sends.Stop(), inForce))
	checkBusyBound(t, k.transport+", cut both ways", "device-a", devAfter, 0)
	if serverAfter > serverBound+loadSlack {
		t.Errorf("%s, cut both ways: server-1 closed its link %v after its last answer, want within %v (WireGuard's handshake retry %v and the busy bound, or the idle bound %v, whichever is lower) and the load's slack %v",
			k.transport, serverAfter, serverBound, wgRetry(), idleBound[k.transport], loadSlack)
	}
	lift()
	wait()
	waitStatus(t, k.dev, linkUp)
}

// serverBoundBothWays is how soon after its last answer server-1 finds
// its link dead once a cut both ways stops device-a's pings: it sent
// only replies to them, so from then on it is not an end still sending
// (docs/design/path-liveness.md, "Busy links": the busy bound holds "at
// any end still sending"). The idle rule finds the link dead within the
// idle bound (I's top and T, "Idle and double failure"), unless
// WireGuard's handshake retry, its first frame of its own (wgRetry
// after its last ping reply), comes first: a sparse sender's next frame
// opens a burst, dead within the busy bound of it ("B1, B2", "Sparse
// sender": dead at a + X + 2.0–4.5 s).
func serverBoundBothWays(transport string) time.Duration {
	return min(idleBound[transport], wgRetry()+busyBound)
}

// deadOneWay: device-a streams to server-1, which sends nothing of its own
// back (a sink); server-1's way is cut, so server-1 is the receive-only end
// whose sending side broke. device-a, the sender, finds the link dead
// within the busy bound; server-1 hears device-a's close notice a trip
// after device-a's close on udp. On reality it can't: device-a's TCP
// stalls without server-1's acknowledgements and the notice waits behind
// the stream, so server-1 has its own frames' deadlines, or none (it
// sends only what expects no answer), and then the idle bound.
func deadOneWay(t *testing.T, k *livenessLink) {
	t.Helper()
	k.server.Start(t, "socat", "-u", "UDP-RECV:9999", "OPEN:/dev/null")
	streamCtx, stop := context.WithCancel(context.Background())
	defer stop()
	// Unconnected (UDP-SENDTO): an ICMP error back doesn't stop it.
	go func() {
		_, _ = k.dev.Exec(streamCtx, "timeout", "30", "sh", "-c", "while :; do echo stream; sleep 0.02; done | socat -u - UDP-SENDTO:"+k.target.String()+":9999")
	}()
	// A busy machine takes seconds to start the sender.
	lab.Eventually(t, 30*time.Second, func() error {
		if n := k.pathSentIn(t, time.Second); n < 20 {
			return fmt.Errorf("device-a's one-way stream isn't flowing: %d packets sent in 1 s", n)
		}
		return nil
	})
	devFrom, serverFrom := len(k.devUp.Output()), len(k.serverUp.Output())
	lift := k.blackhole(t, false)
	defer lift()
	devAfter, devWhy := closed(t, k.devUp, "device-a", devFrom, busyBound+10*time.Second)
	serverAfter, serverWhy := closed(t, k.serverUp, "server-1", serverFrom, idleBound[k.transport]+loadSlack+10*time.Second)
	t.Logf("%s, cut from server-1 under device-a's one-way stream: device-a closed its link %v after its last answer (%q); server-1 %v after its last answer (%q)",
		k.transport, devAfter, devWhy, serverAfter, serverWhy)
	what := k.transport + ", one-way stream, cut from server-1"
	checkBusyBound(t, what, "device-a", devAfter, 0)
	if k.transport == "udp" {
		checkBusyBound(t, what, "server-1, the receive-only end,", serverAfter, labTrip)
		return
	}
	if bound := idleBound[k.transport]; serverAfter > bound+loadSlack {
		t.Errorf("%s: server-1, the receive-only end, closed its link %v after its last answer, want within %v (the idle bound) and the load's slack", what, serverAfter, bound)
	}
}

// checkBusyBound fails the test when a node took longer than the busy
// bound (4.5 s), the load's slack and extra (a notice's trip) to find a
// link under traffic dead, measured from its last answer.
func checkBusyBound(t *testing.T, what, node string, after, extra time.Duration) {
	t.Helper()
	if bound := busyBound + extra; after > bound+loadSlack {
		t.Errorf("%s: %s closed its link %v after its last answer, want within %v (the busy bound) and the load's slack %v", what, node, after, bound, loadSlack)
	}
}

// TestIdleLinksProbeWithinTheirRange: an idle link over reality and over
// udp exchanges one probe and its reply at intervals within the
// transport's idle range (8 to 24 s, 5 to 14 s; the earlier of the two
// ends' draws); then a blackhole both ways is found within the idle bound
// (I's top and T: 26 s, 16 s) of each end's last answer.
func TestIdleLinksProbeWithinTheirRange(t *testing.T) {
	t.Parallel()
	for _, transport := range []string{"reality", "udp"} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			k := upLink(t, transport, "", everyPacket)
			r := idleRange[transport]
			var gaps []time.Duration
			lab.Eventually(t, 5*time.Minute, func() error {
				if gaps = idleGaps(k.capture.Packets()); len(gaps) < idleIntervals {
					return fmt.Errorf("%d idle intervals so far, want %d", len(gaps), idleIntervals)
				}
				return nil
			})
			t.Logf("%s idle: intervals %v", transport, gaps)
			// An end probes no sooner than I's bottom after its last
			// answer, the far end's probe or its own reply, and the
			// earlier end no later than I's top.
			for _, g := range gaps {
				if g < r[0]-100*time.Millisecond || g > r[1]+loadSlack {
					t.Errorf("%s: an idle exchange %v after the one before, want %v to %v", transport, g, r[0], r[1])
				}
			}
			devFrom, serverFrom := len(k.devUp.Output()), len(k.serverUp.Output())
			cut := time.Now()
			lift := k.blackhole(t, true)
			defer lift()
			bound := idleBound[transport]
			devAfter, devWhy := closed(t, k.devUp, "device-a", devFrom, bound+loadSlack+10*time.Second)
			devSeen := time.Since(cut)
			serverAfter, serverWhy := closed(t, k.serverUp, "server-1", serverFrom, bound+loadSlack+10*time.Second)
			t.Logf("%s idle, cut both ways: device-a closed its link %v after its last answer (%q), seen %v after the cut; server-1 %v after its last answer (%q)",
				transport, devAfter, devWhy, devSeen.Round(time.Millisecond), serverAfter, serverWhy)
			for node, after := range map[string]time.Duration{"device-a": devAfter, "server-1": serverAfter} {
				if after > bound+loadSlack {
					t.Errorf("%s idle: %s closed its link %v after its last answer, want within %v (and the load's slack)", transport, node, after, bound)
				}
			}
		})
	}
}

// idleGaps reads idle exchanges from a capture of a link's frames (each
// packet once, as it left the router): a frame after 2 s with none either
// way, answered within 2 s by one the other way, and none more before
// the next 2 s of quiet. It returns the intervals between consecutive
// ones, from the first after the link's first 3 s of quiet on (its setup
// and first ping behind it). Any other frame (a passive keepalive) ends
// the run: the interval across it isn't one.
func idleGaps(packets []lab.Packet) []time.Duration {
	const quiet, answer = 2 * time.Second, 2 * time.Second
	var frames []lab.Packet
	for _, p := range packets {
		if carrying(p) {
			frames = append(frames, p)
		}
	}
	var gaps []time.Duration
	var prev time.Time // the latest exchange's first frame, zero after a frame that ends the run
	started := false
	for i := 0; i < len(frames); i++ {
		p := frames[i]
		afterQuiet := i > 0 && p.Time.Sub(frames[i-1].Time) >= quiet
		if !started {
			started = i > 0 && p.Time.Sub(frames[i-1].Time) >= 3*time.Second
			if !started {
				continue
			}
		}
		exchange := afterQuiet && i+1 < len(frames) && frames[i+1].Src != p.Src && frames[i+1].Time.Sub(p.Time) <= answer &&
			(i+2 >= len(frames) || frames[i+2].Time.Sub(frames[i+1].Time) >= quiet)
		if !exchange {
			prev = time.Time{}
			continue
		}
		if !prev.IsZero() {
			gaps = append(gaps, p.Time.Sub(prev))
		}
		prev = p.Time
		i++
	}
	return gaps
}

// TestIdleGaps: the idle intervals read from a capture: exchanges after
// quiet, one frame each way, from the first after 3 s of quiet; a lone
// frame or a third one in an exchange ends the run.
func TestIdleGaps(t *testing.T) {
	a, b := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	t0 := time.Unix(1_700_000_000, 0)
	var ps []lab.Packet
	frame := func(at time.Duration, from netip.Addr) {
		ps = append(ps, lab.Packet{Time: t0.Add(at), Src: from, Payload: []byte{1}})
	}
	ack := func(at time.Duration, from netip.Addr) { ps = append(ps, lab.Packet{Time: t0.Add(at), Src: from}) }
	ms := time.Millisecond
	// Setup and the ping: frames close together, never a gap.
	frame(0, a)
	frame(100*ms, b)
	frame(1500*ms, a)
	frame(1501*ms, b)
	// Exchanges, either end opening; a bare ack in one changes nothing.
	for _, at := range []time.Duration{9 * time.Second, 20 * time.Second, 31 * time.Second} {
		frame(at, a)
		ack(at+ms, b)
		frame(at+2*ms, b)
	}
	frame(40*time.Second, b)
	frame(40*time.Second+2*ms, a)
	// A lone frame, then a three-frame exchange: no intervals across them.
	frame(50*time.Second, a)
	frame(60*time.Second, a)
	frame(60*time.Second+2*ms, b)
	frame(60*time.Second+4*ms, b)
	frame(70*time.Second, a)
	frame(70*time.Second+2*ms, b)
	frame(80*time.Second, b)
	frame(80*time.Second+2*ms, a)
	want := []time.Duration{11 * time.Second, 11 * time.Second, 9 * time.Second, 10 * time.Second}
	if got := idleGaps(ps); !slices.Equal(got, want) {
		t.Errorf("idle intervals %v, want %v", got, want)
	}
}
