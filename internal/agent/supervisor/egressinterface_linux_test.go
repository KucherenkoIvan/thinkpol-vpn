//go:build linux && !android

package supervisor_test

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	ipsum "github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/checksum"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const exitName = "tp-exit0"

var (
	exitAddr4, exitAddr6 = netip.MustParseAddr("10.66.0.2"), netip.MustParseAddr("fd66::2")
	memberAddr           = netip.MustParseAddr("100.64.0.5")
)

func ip(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
		t.Fatalf("ip %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

// openTun is a TUN device of the test's, up; it goes with the file.
func openTun(t *testing.T, name string) *os.File {
	t.Helper()
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		t.Fatal(err)
	}
	ifr.SetUint16(unix.IFF_TUN | unix.IFF_NO_PI)
	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr); err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), name)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// exitUp gives the interface its IPv6 address too, which Linux takes away whenever it
// goes down.
func exitUp(t *testing.T, name string) {
	t.Helper()
	ip(t, "link", "set", name, "up")
	ip(t, "addr", "add", exitAddr6.String()+"/128", "dev", name, "nodad")
}

// openExit makes the egress interface, a TUN device whose far end (a VPN provider) is
// the test: it notes each UDP datagram the node sends it as "<source> <payload>" and
// answers it, and again with a hop limit that ends at the node. Of a TCP segment it
// notes "<source> tcp".
func (a *arrivals) openExit(t *testing.T) *os.File {
	t.Helper()
	f := openTun(t, exitName)
	ip(t, "addr", "add", exitAddr4.String()+"/32", "dev", exitName)
	exitUp(t, exitName)
	go func() {
		buf := make([]byte, 65536)
		for {
			n, err := f.Read(buf)
			if err != nil {
				return
			}
			pkt := buf[:n]
			addrs, hdr, l4 := 12, 20, pkt[9]
			if pkt[0]>>4 == 6 {
				addrs, hdr, l4 = 8, 40, pkt[6]
			}
			if l4 != unix.IPPROTO_UDP && l4 != unix.IPPROTO_TCP {
				continue
			}
			size := (hdr - addrs) / 2
			src, _ := netip.AddrFromSlice(pkt[addrs : addrs+size])
			dst, _ := netip.AddrFromSlice(pkt[addrs+size : hdr])
			udp, payload := pkt[hdr:], "tcp"
			if l4 == unix.IPPROTO_UDP {
				payload = string(udp[8:])
			}
			a.mu.Lock()
			a.got = append(a.got, fmt.Sprintf("%s %s", src, payload))
			a.mu.Unlock()
			if l4 == unix.IPPROTO_TCP {
				continue
			}
			if src.Is4() {
				answer := udp4Packet(dst, src, int(binary.BigEndian.Uint16(udp[2:])), int(binary.BigEndian.Uint16(udp)), udp[8:])
				for _, ttl := range []byte{64, 1} {
					answer[8] = ttl
					ipChecksum(answer[:20])
					_, _ = f.Write(answer)
				}
			}
		}
	}()
	return f
}

// finPacket ends a TCP connection that conntrack has never seen, as a member's system
// does with the ones it had open when the server restarted.
func finPacket(src, dst netip.Addr) []byte {
	const finAck = 0x11
	p := udp4Packet(src, dst, probePort, 443, make([]byte, 12)) // 20 bytes of TCP header
	p[9] = unix.IPPROTO_TCP
	clear(p[24:])
	p[27], p[31] = 1, 1 // sequence and acknowledgement numbers
	p[32], p[33], p[34] = 5<<4, finAck, 1
	ipsum.Fix(p)
	return p
}

// exitRouting is the supervisor's policy routing in the root namespace, as ip shows it.
func exitRouting(t *testing.T) string {
	t.Helper()
	var out strings.Builder
	for _, f := range []string{"-4", "-6"} {
		rules, err := exec.Command("ip", f, "rule", "show").CombinedOutput()
		if err != nil {
			t.Fatalf("ip rule: %v: %s", err, rules)
		}
		for l := range strings.Lines(string(rules)) {
			if strings.HasPrefix(l, "531") {
				out.WriteString(l)
			}
		}
		// A table without routes is an error.
		routes, _ := exec.Command("ip", f, "route", "show", "table", "29809").Output()
		out.Write(routes)
	}
	return out.String()
}

// defaultByUplink gives the root namespace a container's routing: the internet by a
// default route, the test's uplink's, and no route of its own. What goes by a more
// specific one is refused in container mode.
func defaultByUplink(t *testing.T) {
	t.Helper()
	for f, r := range map[string][2]netip.Addr{"-4": {internet4, upFar4}, "-6": {internet6, upFar6}} {
		was, err := exec.Command("ip", f, "route", "show", "default").Output()
		if err != nil {
			t.Fatal(err)
		}
		ip(t, f, "route", "del", netip.PrefixFrom(r[0], r[0].BitLen()).String())
		ip(t, f, "route", "flush", "default")
		ip(t, f, "route", "add", "default", "via", r[1].String(), "dev", uplink)
		t.Cleanup(func() {
			_ = exec.Command("ip", f, "route", "flush", "default").Run()
			for l := range strings.Lines(string(was)) {
				ip(t, append([]string{f, "route", "add"}, strings.Fields(l)...)...)
			}
		})
	}
}

// egressInterfaceOptions are egressOptions with the egress interface, in a root namespace
// made ready for the mode.
func egressInterfaceOptions(t *testing.T, mode supervisor.Isolation) supervisor.Options {
	t.Helper()
	opts := egressOptions(t)
	opts.EgressInterface = exitName
	if mode != supervisor.IsolationContainer {
		// The larger of all's and the interface's own, which starts as default's, counts.
		rootSysctls(t, "1", "net/ipv4/conf/all/rp_filter", "net/ipv4/conf/default/rp_filter")
		return opts
	}
	rootSysctls(t, "1", "net/ipv4/ip_forward", "net/ipv6/conf/all/forwarding")
	rootSysctls(t, "2", "net/ipv4/conf/all/rp_filter")
	defaultByUplink(t)
	opts.Isolation = mode
	opts, _ = supervisor.WithContainerSysctls(opts)
	return opts
}

// TestEgressInterface: with an egress interface the members' traffic, new flows and
// open ones, leaves by it from its addresses and is answered, under strict reverse-path
// filtering too. Whatever becomes of the interface none of it leaves by the uplink,
// where the dials go on throughout: a member's packet to a dial's own endpoint neither.
// The end of a connection nobody here knows, which isn't masqueraded, leaves by nothing.
// Close leaves no routing behind, and nothing that sites still send is answered.
func TestEgressInterface(t *testing.T) {
	needsLab(t)
	for _, mode := range []supervisor.Isolation{supervisor.IsolationSupervisor, supervisor.IsolationContainer} {
		t.Run(string(mode), func(t *testing.T) { testEgressInterface(t, mode) })
	}
}

func testEgressInterface(t *testing.T, mode supervisor.Isolation) {
	inet, _ := labInternet(t)
	atUplink, dialed := listenIn(t, inet, probePort), listenIn(t, inet, probePort+1)
	expired, unreachable := icmpListenIn(t, inet, icmpTimeExceeded), icmpListenIn(t, inet, icmpUnreachable)
	atExit := &arrivals{}
	opts := egressInterfaceOptions(t, mode)
	tags := []string{"dns4", "dns6", "member"}
	if mode == supervisor.IsolationContainer {
		// Here a member's packets to the dial's endpoint are told from the dial,
		// and leave by the interface.
		tags = append(tags, "member to the dial")
	}
	s, err := supervisor.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = s.Close()
		}
	})
	space := netmap.NewSpaceID()
	tagged := func(tag string) string { return "space=" + space.String() + "#" + tag }
	dial := supervisor.Dial{Address: netip.AddrPortFrom(internet4, probePort+1), Network: "udp"}
	targets := []string{
		internet4.String() + "#dns4", netip.AddrPortFrom(internet6, probePort).String() + "#dns6", dial.Address.String() + "#dial",
	}
	served := supervisor.Space{
		ID: space, Config: []byte(strings.Join(targets, "\n")),
		Egress: supervisor.EgressGrant{IPv4: true, IPv6: true},
	}
	if err := s.SetSpaces([]supervisor.Space{served}); err != nil {
		t.Fatal(err)
	}
	pid := waitReady(t, s, space)[0].PID
	served.Dials = []supervisor.Dial{dial} // a server the map gains
	if err := s.SetSpaces([]supervisor.Space{served}); err != nil {
		t.Fatal(err)
	}
	if mode == supervisor.IsolationContainer {
		pid = os.Getpid() // the worker's network is the test's
	} else {
		supervisor.PollKernel(t, 10*time.Second, "the space's table to follow", func() error {
			if table := spaceTable(t, pid); !strings.Contains(table, fmt.Sprint("dport ", dial.Address.Port())) {
				return errors.New(table)
			}
			return nil
		})
	}

	// The worker's sockets are its resolver's and the dial's here; what the space
	// forwards comes from its TUN device, which the test holds.
	var tun *os.File
	inWorker(t, pid, func() {
		tun = openTun(t, "tp-member0")
		ip(t, "link", "set", "tp-member0", "up")
		ip(t, "route", "add", memberAddr.String()+"/32", "dev", "tp-member0")
	})
	var datagrams [][]byte
	for tag, port := range map[string]int{"member": probePort, "member to the dial": probePort + 1} {
		d := udp4Packet(memberAddr, internet4, probePort, port, []byte(tagged(tag)))
		ipChecksum(d[:20])
		datagrams = append(datagrams, d)
	}
	datagrams = append(datagrams, finPacket(memberAddr, internet4))
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				for _, d := range datagrams {
					_, _ = tun.Write(d)
				}
			}
		}
	})
	t.Cleanup(func() { close(done); wg.Wait() })

	// check waits for the state, then for more of each family's traffic by the
	// interface, or for the dials alone to go on. Each dial heard is another look at
	// the status.
	check := func(what string, want4, want6 bool, code supervisor.EgressError) {
		t.Helper()
		supervisor.Await(t, 10*time.Second, what+": the status", func() error {
			if e := s.Egress(); e.Interface != exitName || e.IPv4 != want4 || e.IPv6 != want6 || e.Err != code {
				return fmt.Errorf("%+v", e)
			}
			return nil
		})
		dials := func(n int) {
			t.Helper()
			before := dialed.count(tagged("dial"))
			supervisor.Await(t, 10*time.Second, what+": the dials go on", func() error {
				if got := dialed.count(tagged("dial")); got < before+n {
					return fmt.Errorf("%d more, want %d", got-before, n)
				}
				return nil
			})
		}
		dials(2)
		before := map[string]int{}
		for _, tag := range tags {
			before[tag] = atExit.count(tagged(tag))
		}
		dials(10)
		for _, tag := range tags {
			if want := want4 && tag != "dns6" || want6 && tag == "dns6"; want != (atExit.count(tagged(tag)) > before[tag]) {
				t.Errorf("%s: %s left by the interface: %v, want %v", what, tag, !want, want)
			}
		}
		if got := atUplink.list(); len(got) > 0 {
			t.Fatalf("%s: members' traffic left by the uplink: %q", what, got)
		}
		for _, l := range atExit.list() {
			if strings.HasSuffix(l, " tcp") || strings.HasPrefix(l, memberAddr.String()+" ") {
				t.Fatalf("%s: left by the interface: %q", what, l)
			}
		}
		if n := dialed.count(tagged("member to the dial")); n > 0 {
			t.Fatalf("%s: %d of a member's packets left as the dial's", what, n)
		}
		if n := expired.count(); n > 0 {
			t.Fatalf("%s: %d ICMP errors to a site left by the uplink", what, n)
		}
	}

	check("missing at the start", false, false, supervisor.EgressInterfaceDown)
	exit := atExit.openExit(t)
	check("there", true, true, "")
	supervisor.Await(t, 10*time.Second, "an answer", func() error {
		for _, l := range probeLines(s, space) {
			if l == "got "+internet4.String()+" "+tagged("dns4") {
				return nil
			}
		}
		return errors.New("none")
	})
	ip(t, "link", "set", exitName, "down")
	check("down", false, false, supervisor.EgressInterfaceDown)
	exitUp(t, exitName)
	check("up again", true, true, "")
	_ = exit.Close()
	check("deleted", false, false, supervisor.EgressInterfaceDown)
	exit = atExit.openExit(t)
	check("made again", true, true, "")
	ip(t, "link", "set", exitName, "down")
	exitUp(t, exitName) // too fast for the supervisor to see it gone
	check("a short break", true, true, "")
	for _, to := range [][2]string{{exitName, "tp-other0"}, {"tp-other0", exitName}} {
		ip(t, "link", "set", to[0], "down")
		ip(t, "link", "set", to[0], "name", to[1])
		exitUp(t, to[1])
		if to[1] == exitName {
			check("renamed back", true, true, "")
		} else {
			check("renamed", false, false, supervisor.EgressInterfaceDown)
		}
	}
	ip(t, "addr", "del", exitAddr6.String()+"/128", "dev", exitName)
	check("without its IPv6 address", true, false, "")
	for exec.Command("ip", "rule", "del", "priority", "5313").Run() == nil {
	}
	check("its rules deleted by something else", true, false, "")

	// What reaches the interface for no flow is answered by it or not at all: the
	// root namespace's own reset or port unreachable included.
	if out, err := exec.Command("ip", "route", "get", internet4.String(), "from", exitAddr4.String()).CombinedOutput(); err != nil || !strings.Contains(string(out), exitName) {
		t.Errorf("what the node sends from the interface's address: %v %s", err, out)
	}

	closed = true
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := supervisor.ClearLeftovers(opts); err != nil {
			t.Error(err)
		}
	})
	// The interface's routes went with Close: a strict filter would drop these before the
	// supervisor's table sees them. And the limit on ICMP errors would hide an answer.
	rootSysctls(t, "2", "net/ipv4/conf/all/rp_filter")
	rootSysctls(t, "0", "net/ipv4/icmp_ratelimit")
	late := udp4Packet(internet4, exitAddr4, probePort, int(supervisor.MasqueradePorts[0]), []byte("late"))
	ipChecksum(late[:20])
	for range 5 {
		if _, err := exit.Write(late); err != nil {
			t.Fatal(err)
		}
	}
	awaitDrops(t, "input", 0, 5)
	if n := unreachable.count(); n > 0 {
		t.Errorf("%d answers to a site left by the uplink after Close", n)
	}
	if got := exitRouting(t); got != "" {
		t.Errorf("Close left the egress routing: %q", got)
	}
	if got := atUplink.list(); len(got) > 0 {
		t.Errorf("members' traffic left by the uplink: %q", got)
	}
}

// TestDialByTheEgressInterface: such a dial leaves by the interface and never by the
// uplink, whatever becomes of the interface and whether members may leave or not, from
// the moment SetSpaces that says so returns. The other dials keep the uplink.
func TestDialByTheEgressInterface(t *testing.T) {
	needsLab(t)
	for _, mode := range []supervisor.Isolation{supervisor.IsolationSupervisor, supervisor.IsolationContainer} {
		t.Run(string(mode), func(t *testing.T) { testDialByTheEgressInterface(t, mode) })
	}
}

func testDialByTheEgressInterface(t *testing.T, mode supervisor.Isolation) {
	inet, _ := labInternet(t)
	atUplink, others := listenIn(t, inet, probePort+1), listenIn(t, inet, probePort+2)
	atExit := &arrivals{}
	opts := egressInterfaceOptions(t, mode)
	s, err := supervisor.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	space := netmap.NewSpaceID()
	tagged := func(tag string) string { return "space=" + space.String() + "#" + tag }
	// serve gives the two dials another tag each time, so the ones of the map before
	// are told apart.
	var by4, by6 string
	serve := func(name string, byExit bool, egress supervisor.EgressGrant) {
		t.Helper()
		by4, by6 = tagged(name+"4"), tagged(name+"6")
		sp := supervisor.Space{ID: space, Egress: egress}
		var targets []string
		for _, d := range []struct {
			addr netip.Addr
			port uint16
			tag  string
			by   bool
		}{{internet4, probePort + 1, name + "4", byExit}, {internet6, probePort + 1, name + "6", byExit}, {internet4, probePort + 2, "other", false}} {
			at := netip.AddrPortFrom(d.addr, d.port)
			targets = append(targets, at.String()+"#"+d.tag)
			sp.Dials = append(sp.Dials, supervisor.Dial{Address: at, Network: "udp", ByEgressInterface: d.by})
		}
		sp.Config = []byte(strings.Join(targets, "\n"))
		if err := s.SetSpaces([]supervisor.Space{sp}); err != nil {
			t.Fatal(err)
		}
	}
	// check waits for the state, then for a second of the other dial.
	check := func(what string, there bool) {
		t.Helper()
		supervisor.Await(t, 10*time.Second, what+": the status", func() error {
			if e := s.Egress(); e.IPv4 != there || e.IPv6 != there {
				return fmt.Errorf("%+v", e)
			}
			return nil
		})
		more := func(n int) {
			t.Helper()
			before := others.count(tagged("other"))
			supervisor.Await(t, 10*time.Second, what+": the other dial goes on", func() error {
				if got := others.count(tagged("other")); got < before+n {
					return fmt.Errorf("%d more, want %d", got-before, n)
				}
				return nil
			})
		}
		more(2)
		before4, before6 := atExit.count(by4), atExit.count(by6)
		more(10)
		if got4, got6 := atExit.count(by4) > before4, atExit.count(by6) > before6; got4 != there || got6 != there {
			t.Errorf("%s: left by the interface: IPv4 %v, IPv6 %v; want %v", what, got4, got6, there)
		}
		if n := atUplink.count(by4) + atUplink.count(by6); n > 0 {
			t.Fatalf("%s: %d left by the uplink", what, n)
		}
		if n := atExit.count(tagged("other")); n > 0 {
			t.Fatalf("%s: %d of the other dial left by the interface", what, n)
		}
	}

	none, all := supervisor.EgressGrant{}, supervisor.EgressGrant{IPv4: true, IPv6: true}
	serve("first", true, none)
	pid := waitReady(t, s, space)[0].PID
	check("missing at the start", false)
	exit := atExit.openExit(t)
	check("there", true)
	ip(t, "link", "set", exitName, "down")
	check("down", false)
	exitUp(t, exitName)
	check("up again", true)
	_ = exit.Close()
	check("deleted", false)

	serve("p2p", false, none)
	supervisor.Await(t, 10*time.Second, "the dials by the uplink", func() error {
		if a, b := atUplink.count(by4), atUplink.count(by6); a == 0 || b == 0 {
			return fmt.Errorf("IPv4 %d, IPv6 %d", a, b)
		}
		return nil
	})
	serve("back", true, all)
	if mode != supervisor.IsolationContainer {
		// Past the space's table a member's packet would pass for the dial.
		supervisor.PollKernel(t, 10*time.Second, "members refused at the dial's endpoint", func() error {
			if table := spaceTable(t, pid); !strings.Contains(table, fmt.Sprint("dport ", probePort+1)) {
				return errors.New(table)
			}
			return nil
		})
	}
	check("back by the missing interface", false)
	atExit.openExit(t)
	check("made again", true)
	if mode != supervisor.IsolationContainer {
		return
	}

	// The kernel ends a dead worker's connections, with no user to tell them by, when
	// the routes that kept them on the interface are gone.
	end, err := net.DialUDP("udp", &net.UDPAddr{IP: exitAddr4.AsSlice()}, &net.UDPAddr{IP: internet4.AsSlice(), Port: probePort + 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = end.Close() }()
	if _, err := end.Write([]byte("the end")); err != nil {
		t.Fatal(err)
	}
	supervisor.Await(t, 10*time.Second, "a connection by the interface", func() error {
		if atExit.count("the end") == 0 {
			return errors.New("none")
		}
		return nil
	})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := supervisor.ClearLeftovers(opts); err != nil {
			t.Error(err)
		}
	})
	before := dropped(t, "output")
	_, _ = end.Write([]byte("the end")) // the firewall's refusal is an error here
	awaitDrops(t, "output", before, 1)
}
