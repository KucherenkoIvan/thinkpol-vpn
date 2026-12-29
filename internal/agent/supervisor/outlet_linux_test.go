//go:build linux && !android

package supervisor_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/outlet"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
)

func runTestOutlet() int {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := outlet.Run(log); err != nil {
		log.Error("the outlet", "err", err)
		return 1
	}
	return 0
}

// The machine's addresses, the internet's behind its gateway, and a member's in the overlay.
const (
	machine4, gateway4, world4, private4 = "192.0.2.2", "192.0.2.1", "198.51.100.1", "10.9.0.1"
	exit4, member4, member6              = "100.64.0.1", "100.64.0.2", "fd00:1::2"
	outPort                              = 7007
)

// outletLab is this node as a member's machine, with the internet and a member, whose packets
// come without WireGuard, in namespaces of their own. Whoever connects to the internet's port
// hears its own address, and what it says after that.
type outletLab struct {
	*supervisor.Outlet
	t       *testing.T
	reports chan *supervisor.EgressInfo
	config  dataplane.OutletConfig
}

func startOutlet(t *testing.T, change func(*supervisor.OutletOptions)) *outletLab {
	t.Helper()
	needsLab(t)
	for _, ns := range []string{"world", "member"} {
		ip(t, "netns", "add", ns)
		t.Cleanup(func() { _ = exec.Command("ip", "netns", "del", ns).Run() })
		ip(t, "-n", ns, "link", "set", "lo", "up")
	}
	ip(t, "link", "add", "up0", "type", "veth", "peer", "name", "up0", "netns", "world")
	t.Cleanup(func() { _ = exec.Command("ip", "link", "del", "up0").Run() })
	ip(t, "addr", "add", machine4+"/24", "dev", "up0")
	ip(t, "-n", "world", "addr", "add", gateway4+"/24", "dev", "up0")
	ip(t, "-n", "world", "addr", "add", world4+"/32", "dev", "lo")
	ip(t, "-n", "world", "addr", "add", private4+"/32", "dev", "lo")
	ip(t, "-n", "world", "link", "set", "up0", "up")
	uplinkUp(t)

	dev, err := tun.CreateInNamespace("/run/netns/member", "tun0", 1380)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dev.Close() })
	ip(t, "-n", "member", "addr", "add", member4+"/32", "dev", "tun0")
	ip(t, "-n", "member", "addr", "add", member6+"/128", "dev", "tun0", "nodad")
	ip(t, "-n", "member", "link", "set", "tun0", "up")
	ip(t, "-n", "member", "route", "add", "default", "dev", "tun0")
	ip(t, "-n", "member", "-6", "route", "add", "default", "dev", "tun0")

	l := &outletLab{t: t, reports: make(chan *supervisor.EgressInfo, 100)}
	o := supervisor.OutletOptions{
		Pass:   func(bool) error { return nil },
		Report: func(e *supervisor.EgressInfo) { l.reports <- e },
		Log:    slog.New(slog.NewTextHandler(t.Output(), nil)),
	}
	if change != nil {
		change(&o)
	}
	l.Outlet = supervisor.NewOutlet(o)
	l.config = dataplane.OutletConfig{
		Addresses: []netip.Addr{netip.MustParseAddr(exit4)}, Networks: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd00:1::/64")},
		Peers: [][]netip.Addr{{netip.MustParseAddr(member4), netip.MustParseAddr(member6)}}, MTU: 1380,
	}
	l.carry(dev)
	l.Update(l.config)
	t.Cleanup(func() { l.Update(dataplane.OutletConfig{}) })
	return l
}

func uplinkUp(t *testing.T) {
	t.Helper()
	ip(t, "link", "set", "up0", "up")
	ip(t, "route", "replace", "default", "via", gateway4, "metric", "1")
}

// carry takes the member's packets to the outlet and back.
func (l *outletLab) carry(dev wgtun.Device) {
	const head = 16 // a TUN's own, ahead of a packet
	answers := make(chan []byte, 512)
	l.config.Answer = func(p []byte) { answers <- append(make([]byte, head, head+len(p)), p...) }
	go func() {
		for first := range answers {
			batch := [][]byte{first}
			for len(answers) > 0 && len(batch) < dev.BatchSize() {
				batch = append(batch, <-answers)
			}
			_, _ = dev.Write(batch, head)
		}
	}()
	go func() {
		bufs, sizes := make([][]byte, dev.BatchSize()), make([]int, dev.BatchSize())
		for i := range bufs {
			bufs[i] = make([]byte, head+1<<16)
		}
		for {
			n, err := dev.Read(bufs, sizes, head)
			if err != nil {
				return
			}
			var packets [][]byte
			for i := range n {
				packets = append(packets, bufs[i][:head+sizes[i]])
			}
			l.Send(packets, head)
		}
	}()
}

// says waits for a report of the uplink, or of why there is none.
func (l *outletLab) says(uplink string, why supervisor.EgressError) *supervisor.EgressInfo {
	l.t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case e := <-l.reports:
			if e != nil && e.Uplink == uplink && e.Err == why {
				return e
			}
			l.t.Logf("%+v", e)
		case <-timeout:
			l.t.Fatalf("no report of %q, %q", uplink, why)
		}
	}
}

// serve echoes in the internet and on the machine itself, after the caller's address.
func (l *outletLab) serve() {
	l.t.Helper()
	for addr, ns := range map[string]string{world4: "/run/netns/world", private4: "/run/netns/world", gateway4: "/run/netns/world", machine4: "/proc/self/ns/net"} {
		at := net.JoinHostPort(addr, strconv.Itoa(outPort))
		var tcp net.Listener
		var udp net.PacketConn
		var err, uerr error
		inNetns(l.t, ns, func() { tcp, err = net.Listen("tcp", at); udp, uerr = net.ListenPacket("udp", at) })
		if err != nil || uerr != nil {
			l.t.Fatal(err, uerr)
		}
		l.t.Cleanup(func() { _ = tcp.Close(); _ = udp.Close() })
		go func() {
			for {
				c, err := tcp.Accept()
				if err != nil {
					return
				}
				go func() {
					defer func() { _ = c.Close() }()
					_, _ = c.Write([]byte(seenAs(c.RemoteAddr())))
					_, _ = io.Copy(c, c)
				}()
			}
		}()
		go func() {
			b := make([]byte, 1500)
			for {
				_, from, err := udp.ReadFrom(b)
				if err != nil {
					return
				}
				_, _ = udp.WriteTo([]byte(seenAs(from)), from)
			}
		}()
	}
}

// seenAs is the IPv4 address in 15 bytes.
func seenAs(a net.Addr) string {
	return fmt.Sprintf("%-15s", netip.MustParseAddrPort(a.String()).Addr().Unmap())
}

func (l *outletLab) dial(network, to string) (c net.Conn, err error) {
	l.t.Helper()
	d := net.Dialer{Timeout: 5 * time.Second, Control: func(network, _ string, c syscall.RawConn) (err error) {
		return errors.Join(c.Control(func(fd uintptr) { // or a socket hears nothing of "unreachable"
			switch network {
			case "udp4":
				err = unix.SetsockoptInt(int(fd), unix.SOL_IP, unix.IP_RECVERR, 1)
			case "udp6":
				err = unix.SetsockoptInt(int(fd), unix.SOL_IPV6, unix.IPV6_RECVERR, 1)
			}
		}), err)
	}}
	inNetns(l.t, "/run/netns/member", func() { c, err = d.Dial(network, net.JoinHostPort(to, strconv.Itoa(outPort))) })
	if err != nil {
		return nil, err
	}
	l.t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	return c, nil
}

// ask returns whom the far end sees.
func (l *outletLab) ask(network, to string) (string, error) {
	l.t.Helper()
	c, err := l.dial(network, to)
	if err != nil {
		return "", err
	}
	if network == "udp" {
		if _, err := c.Write([]byte("who")); err != nil {
			return "", err
		}
	}
	b := make([]byte, 15)
	_, err = io.ReadFull(c, b)
	return strings.TrimSpace(string(b)), err
}

// refused is for what a member hears of at once.
func (l *outletLab) refused(what string, to ...string) {
	l.t.Helper()
	for _, to := range to {
		for _, network := range []string{"tcp", "udp"} {
			began := time.Now()
			seen, err := l.ask(network, to)
			if err == nil || errors.Is(err, os.ErrDeadlineExceeded) || time.Since(began) > 3*time.Second {
				l.t.Errorf("%s: %s to %s in %v: %q, %v", what, network, to, time.Since(began), seen, err)
			}
		}
	}
}

func (l *outletLab) goes(what, to, as string) {
	l.t.Helper()
	for _, network := range []string{"tcp", "udp"} {
		if seen, err := l.ask(network, to); err != nil || seen != as {
			l.t.Errorf("%s: %s to %s: %q, %v", what, network, to, seen, err)
		}
	}
}

func outletPID(t *testing.T) int {
	t.Helper()
	out, _ := exec.Command("pgrep", "-u", strconv.Itoa(supervisor.OutletUID)).Output()
	pids := strings.Fields(string(out))
	if len(pids) != 1 {
		return 0
	}
	pid, err := strconv.Atoi(pids[0])
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestWhatTheOutletOpens(t *testing.T) {
	l := startOutlet(t, func(o *supervisor.OutletOptions) {
		o.Allowed = []netip.Prefix{netip.MustParsePrefix("10.9.0.0/24"), netip.MustParsePrefix(machine4 + "/32")}
	})
	l.serve()
	if e := l.says("up0", ""); !e.IPv4 || e.IPv6 {
		t.Errorf("%+v", e)
	}
	l.goes("the internet", world4, machine4)
	l.goes("a private network that may be reached", private4, machine4)
	if out, err := exec.Command("ip", "netns", "exec", "member", "ping", "-c", "1", "-W", "5", world4).CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
	l.refused("the machine itself, whatever may be reached", machine4)
	l.refused("the network it is on", gateway4)
	l.refused("IPv6 without any", "2606:4700::1111")

	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", outletPID(t)))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"CapPrm:\t0000000000000000", "CapEff:\t0000000000000000", "NoNewPrivs:\t1", fmt.Sprintf("Gid:\t%d", supervisor.OutletUID)} {
		if !strings.Contains(string(status), want) {
			t.Errorf("no %q in\n%s", want, status)
		}
	}
}

// Without an uplink nothing goes, and with another what there was ends. The outlet's end ends
// all, and no process stays.
func TestTheOutletFollowsTheUplink(t *testing.T) {
	l := startOutlet(t, nil)
	l.serve()
	l.says("up0", "")
	l.refused("a private network", private4)
	ended := func(c net.Conn, what string) {
		t.Helper()
		if _, err := c.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("%s: the connection goes on: %v", what, err)
		}
	}
	open := func() net.Conn {
		t.Helper()
		c, err := l.dial("tcp", world4)
		if err == nil {
			_, err = io.ReadFull(c, make([]byte, 15))
		}
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := open()
	ip(t, "link", "set", "up0", "down")
	l.says("", supervisor.EgressNoDefaultRoute)
	ended(c, "the uplink is down")
	l.refused("no uplink", world4)
	uplinkUp(t)
	l.says("up0", "")
	l.goes("it is back", world4, machine4)

	c = open()
	if err := unix.Kill(outletPID(t), unix.SIGKILL); err != nil {
		t.Fatal(err)
	}
	l.says("up0", "")
	l.goes("the next process", world4, machine4)

	l.Update(dataplane.OutletConfig{})
	if pid := outletPID(t); pid != 0 {
		t.Errorf("process %d is left", pid)
	}
	if _, err := l.dial("tcp", world4); err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Errorf("a connection without an outlet: %v", err)
	}
	_ = c
}

// By an egress interface that no route goes to, as a VPN provider's with "Table = off".
func TestTheOutletsInterface(t *testing.T) {
	needsLab(t)
	const name = "out0"
	rootSysctls(t, "0", "net/ipv4/conf/all/rp_filter")
	l := startOutlet(t, func(o *supervisor.OutletOptions) { o.Interface = name })
	l.says("", supervisor.EgressInterfaceDown)
	l.refused("no interface", world4)
	dev := openTun(t, name)
	if err := os.WriteFile("/proc/sys/net/ipv4/conf/"+name+"/rp_filter", []byte("1"), 0); err != nil {
		t.Fatal(err)
	}
	ip(t, "addr", "add", exitAddr4.String()+"/32", "dev", name)
	ip(t, "addr", "add", exitAddr6.String()+"/128", "dev", name, "nodad")
	ip(t, "link", "set", name, "up")
	l.says("", supervisor.EgressUplinkUnusable)
	l.refused("it would hear no answer", world4)
	if err := os.WriteFile("/proc/sys/net/ipv4/conf/"+name+"/rp_filter", []byte("2"), 0); err != nil {
		t.Fatal(err)
	}
	ip(t, "addr", "add", "10.66.0.3/32", "dev", name) // nobody says that rp_filter has changed
	if e := l.says(name, ""); !e.IPv4 || e.IPv6 {
		t.Errorf("without a route for IPv6: %+v", e)
	}
	ip(t, "-6", "route", "add", "default", "dev", name, "metric", "5000")
	for !l.says(name, "").IPv6 {
	}
	c, err := l.dial("udp", world4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("by the interface")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 1500)
	for {
		_ = dev.SetReadDeadline(time.Now().Add(10 * time.Second))
		n, err := dev.Read(b)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(string(b[:n]), "by the interface") {
			if src := netip.AddrFrom4([4]byte(b[12:16])); src != exitAddr4 {
				t.Errorf("from %v", src)
			}
			break
		}
	}
}

// As many connections as there may be, the first of each member's fast, and then nobody reads:
// the process has the memory for them, and for what comes after.
func TestTheOutletsMemory(t *testing.T) {
	needsLab(t)
	const small = "4096 16384 131072" // the rest is the kernel's, of which a test machine has less
	rootSysctls(t, small, "net/ipv4/tcp_rmem", "net/ipv4/tcp_wmem")
	members := []string{member4, "100.64.0.3", "100.64.0.4", "100.64.0.5", "100.64.0.6"}
	l := startOutlet(t, nil)
	l.config.Peers = nil
	for i, m := range members {
		if i > 0 {
			ip(t, "-n", "member", "addr", "add", m+"/32", "dev", "tun0")
		}
		l.config.Peers = append(l.config.Peers, []netip.Addr{netip.MustParseAddr(m)})
	}
	l.Update(l.config)
	l.says("up0", "")
	var far net.Listener
	var err error
	inNetns(t, "/run/netns/world", func() {
		if err = os.WriteFile("/proc/sys/net/ipv4/tcp_rmem", []byte(small), 0); err == nil {
			far, err = net.Listen("tcp", fmt.Sprintf("%s:%d", world4, outPort))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = far.Close() }()
	pid := outletPID(t)
	connect := func(from string) (near, end net.Conn, err error) {
		inNetns(t, "/run/netns/member", func() {
			d := net.Dialer{Timeout: 5 * time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}
			near, err = d.Dial("tcp", far.Addr().String())
		})
		if err != nil {
			return nil, nil, err
		}
		if end, err = far.Accept(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = near.Close(); _ = end.Close() })
		return near, end, nil
	}
	fill := func(c net.Conn) {
		b := make([]byte, 64<<10)
		for {
			_ = c.SetWriteDeadline(time.Now().Add(time.Second))
			if _, err := c.Write(b); err != nil {
				return
			}
		}
	}
	var stuck sync.WaitGroup
	open := 0
	for _, m := range members[:4] {
		for i := range 512 {
			near, end, err := connect(m)
			if err != nil {
				t.Fatalf("connection %d: %v", open, err)
			}
			open++
			for _, ends := range [][2]net.Conn{{near, end}, {end, near}} {
				stuck.Go(func() {
					if i < 8 {
						go func() { _, _ = io.CopyN(io.Discard, ends[1], 16<<20) }()
					}
					fill(ends[0])
				})
			}
		}
		if _, _, err := connect(m); err == nil {
			t.Errorf("%s has one more than one may", m)
		}
	}
	if _, _, err := connect(members[4]); err == nil {
		t.Error("one more than all may have")
	}
	stuck.Wait()
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil || outletPID(t) != pid {
		t.Fatalf("the process ended with %d connections: %v", open, err)
	}
	for _, line := range strings.Split(string(status), "\n") {
		if f := strings.Fields(line); len(f) == 3 && (f[0] == "VmRSS:" || f[0] == "VmData:") {
			t.Log(line)
			if kb, _ := strconv.Atoi(f[1]); f[0] == "VmRSS:" && kb > 420<<10 {
				t.Errorf("more than its share: %s", line)
			}
		}
	}
}

// TestOutletThroughput is of the outlet and the ways to it alone, without WireGuard.
func TestOutletThroughput(t *testing.T) {
	l := startOutlet(t, nil)
	l.says("up0", "")
	server := exec.Command("ip", "netns", "exec", "world", "iperf3", "-s")
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Process.Kill(); _ = server.Wait() })
	time.Sleep(500 * time.Millisecond) //nolint:forbidigo // iperf3 doesn't say when it listens
	for _, c := range []string{"", "-R", "-P 8", "-P 8 -R"} {
		args := append([]string{"netns", "exec", "member", "iperf3", "-c", world4, "-t", "5", "-O", "1", "-J"}, strings.Fields(c)...)
		out, err := exec.Command("ip", args...).Output()
		var r struct {
			End struct {
				Got struct {
					Rate float64 `json:"bits_per_second"`
				} `json:"sum_received"`
			}
		}
		if err != nil || json.Unmarshal(out, &r) != nil {
			t.Fatalf("iperf3 %s: %v\n%s", c, err, out)
		}
		t.Logf("iperf3 %s: %.0f Mbit/s", c, r.End.Got.Rate/1e6)
	}
}
