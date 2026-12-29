//go:build linux && !android

package firewall_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

const (
	real4 = "203.0.113.80"
	real6 = "2001:db8:ab::80"
	// Of the sites at the real addresses, one goes direct and the other by the tunnel.
	direct4, tunnelled4 = "240.0.0.5", "240.0.0.6"
	direct6, tunnelled6 = "2001:2::5", "2001:2::6"

	aroundTunnel4, aroundTunnel6 = "192.0.2.2", "2001:db8:1::2"
	byTunnel4, byTunnel6         = "10.88.0.1", "2001:db8:88::1"
)

// sitesPair is a device in mode tunnel. The gateway answers at the real addresses and, at the end
// of the tunnel, at the sites' too.
func sitesPair(t *testing.T) *pair {
	t.Helper()
	p := ksPair(t)
	tunnel(t, p)
	table, mark := fmt.Sprint(routetable.Table), fmt.Sprint(routetable.Mark)
	for _, a := range []string{real4 + "/32", direct4 + "/32", tunnelled4 + "/32", real6 + "/128", direct6 + "/128", tunnelled6 + "/128"} {
		p.ip(t, p.gw, "addr", "add", a, "dev", "lo")
	}
	for _, f := range [][]string{{"-4", "240.0.0.0/5", "10.88.0.2"}, {"-6", "2001:2::/48", "2001:db8:88::2"}} {
		p.ip(t, p.dev, f[0], "route", "add", "default", "via", f[2], "dev", "thinkpol0", "table", table)
		p.ip(t, p.dev, f[0], "rule", "add", "pref", "5299", "to", f[1], "lookup", table)
		p.ip(t, p.dev, f[0], "rule", "add", "pref", "5300", "lookup", "main", "suppress_prefixlength", "0")
		p.ip(t, p.dev, f[0], "rule", "add", "pref", "5301", "not", "fwmark", mark, "lookup", table)
	}
	sayWho(t, p.gw)
	return p
}

// sayWho answers a connection to port 80 with whom it is from and where it came, and then what
// it is sent.
func sayWho(t *testing.T, ns string) {
	t.Helper()
	var l net.Listener
	var err error
	inNS(t, ns, func() { l, err = net.Listen("tcp", ":80") })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = fmt.Fprintln(c, hostOf(c.RemoteAddr()), hostOf(c.LocalAddr()))
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					_, _ = fmt.Fprint(c, line)
				}
			}()
		}
	}()
}

func hostOf(a net.Addr) string {
	return netip.MustParseAddrPort(a.String()).Addr().Unmap().String()
}

type opened struct {
	net.Conn
	r *bufio.Reader
}

func (o opened) line() (string, error) {
	_ = o.SetReadDeadline(time.Now().Add(3 * time.Second))
	s, err := o.r.ReadString('\n')
	return strings.TrimSpace(s), err
}

// echoes is whether the connection still goes both ways.
func (o opened) echoes() bool {
	_, err := fmt.Fprintln(o, "still here")
	if err != nil {
		return false
	}
	s, err := o.line()
	return err == nil && s == "still here"
}

// open connects from ns, by interface dev if set, and gives what sayWho says.
func open(t *testing.T, ns, to, dev string) (opened, string) {
	t.Helper()
	d := net.Dialer{Timeout: 3 * time.Second}
	if dev != "" {
		d.Control = func(_, _ string, c syscall.RawConn) (err error) {
			return errors.Join(c.Control(func(fd uintptr) { err = unix.BindToDevice(int(fd), dev) }), err)
		}
	}
	var c net.Conn
	var err error
	inNS(t, ns, func() { c, err = d.Dial("tcp", net.JoinHostPort(to, "80")) })
	if err != nil {
		return opened{}, "no connection"
	}
	t.Cleanup(func() { _ = c.Close() })
	o := opened{Conn: c, r: bufio.NewReader(c)}
	who, err := o.line()
	if err != nil {
		who = "no answer"
	}
	return o, who
}

func (p *pair) goes(t *testing.T, from, to, want string) opened {
	t.Helper()
	o, who := open(t, from, to, "")
	if who != want {
		t.Errorf("to %s: %s, want %s", to, who, want)
	}
	return o
}

func (p *pair) sites(t *testing.T, timeout time.Duration) *firewall.Sites {
	t.Helper()
	ns, err := unix.Open("/run/netns/"+p.dev, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	s, err := firewall.NewSitesIn(ns, "thinkpol0", timeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.Close(), unix.Close(ns) })
	return s
}

func addrs(pairs ...string) map[netip.Addr]netip.Addr {
	m := map[netip.Addr]netip.Addr{}
	for i := 0; i < len(pairs); i += 2 {
		m[netip.MustParseAddr(pairs[i])] = netip.MustParseAddr(pairs[i+1])
	}
	return m
}

func add(t *testing.T, s *firewall.Sites, site, to string) {
	t.Helper()
	if err := s.Add(netip.MustParseAddr(site), netip.MustParseAddr(to)); err != nil {
		t.Fatal(err)
	}
}

// Of two sites at one address each goes its own way, and the address itself by its own rule.
func TestADirectSiteGoesAroundTheTunnel(t *testing.T) {
	p := sitesPair(t)
	s := p.sites(t, time.Minute)
	add(t, s, direct4, real4)
	add(t, s, direct6, real6)
	for to, want := range map[string]string{
		direct4: aroundTunnel4 + " " + real4, tunnelled4: byTunnel4 + " " + tunnelled4, real4: byTunnel4 + " " + real4,
		direct6: aroundTunnel6 + " " + real6, tunnelled6: byTunnel6 + " " + tunnelled6, real6: byTunnel6 + " " + real6,
	} {
		p.goes(t, p.dev, to, want)
	}
	if !p.ping4(t, direct4) || !p.ping(t, direct6) {
		t.Error("a direct site answers no ping")
	}
	// By the physical interface, whatever the rules of routing say.
	if _, who := open(t, p.dev, direct4, "eth0"); who != aroundTunnel4+" "+real4 {
		t.Errorf("by eth0 to a direct site: %s", who)
	}
	for _, to := range []string{tunnelled4, tunnelled6} {
		if _, who := open(t, p.dev, to, "eth0"); who != "no connection" {
			t.Errorf("a site's address on the physical network: %s", who)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if left := p.table(t); strings.Contains(left, firewall.SitesTable) {
		t.Errorf("left: %s", left)
	}
}

func TestADirectSitesDatagrams(t *testing.T) {
	p := sitesPair(t)
	s := p.sites(t, time.Minute)
	for _, f := range [][3]string{{direct4, real4, aroundTunnel4}, {direct6, real6, aroundTunnel6}} {
		add(t, s, f[0], f[1])
		var server net.PacketConn
		var client net.Conn
		var err, err2 error
		inNS(t, p.gw, func() { server, err = net.ListenPacket("udp", net.JoinHostPort(f[1], "5000")) })
		inNS(t, p.dev, func() { client, err2 = net.Dial("udp", net.JoinHostPort(f[0], "5000")) })
		if err := errors.Join(err, err2); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = errors.Join(server.Close(), client.Close()) }()
		b := make([]byte, 10)
		_ = server.SetDeadline(time.Now().Add(3 * time.Second))
		_ = client.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := client.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		n, from, err := server.ReadFrom(b)
		if err != nil || string(b[:n]) != "hello" || hostOf(from) != f[2] {
			t.Fatalf("%q from %v: %v", b[:n], from, err)
		}
		if _, err := server.WriteTo([]byte("hi"), from); err != nil {
			t.Fatal(err)
		}
		if n, err := client.Read(b); err != nil || string(b[:n]) != "hi" {
			t.Errorf("the answer: %q, %v", b[:n], err)
		}
	}
}

// A connection doesn't outlive the rule that let it go direct, and nothing of it gets out. One in
// the tunnel stays there, for the TUN to reset.
func TestASitesRuleChanges(t *testing.T) {
	p := sitesPair(t)
	s := p.sites(t, time.Minute)
	if err := s.Set(addrs(direct4, real4, direct6, real6)); err != nil {
		t.Fatal(err)
	}
	was4, was6 := p.goes(t, p.dev, direct4, aroundTunnel4+" "+real4), p.goes(t, p.dev, direct6, aroundTunnel6+" "+real6)
	in := p.goes(t, p.dev, tunnelled4, byTunnel4+" "+tunnelled4)
	if err := s.Set(addrs(tunnelled4, real4)); err != nil {
		t.Fatal(err)
	}
	if was4.echoes() || was6.echoes() {
		t.Error("a connection goes on around the tunnel after its rule changed")
	}
	if !in.echoes() {
		t.Error("a connection in the tunnel ended when its site became direct")
	}
	p.goes(t, p.dev, direct4, byTunnel4+" "+direct4)
	p.goes(t, p.dev, direct6, byTunnel6+" "+direct6)
	p.goes(t, p.dev, tunnelled4, aroundTunnel4+" "+real4)
}

// An address that comes to mean another site's leads there at once.
func TestASitesAddressIsGivenAgain(t *testing.T) {
	p := sitesPair(t)
	s := p.sites(t, time.Minute)
	add(t, s, direct4, real4)
	add(t, s, direct4, entry4)
	p.goes(t, p.dev, direct4, aroundTunnel4+" "+entry4)
	p.nft(t, "delete", "table", "inet", firewall.SitesTable)
	add(t, s, tunnelled4, real4)
	p.goes(t, p.dev, direct4, aroundTunnel4+" "+entry4)
	p.goes(t, p.dev, tunnelled4, aroundTunnel4+" "+real4)
}

func TestADirectSiteRunsOutWithoutTheAgent(t *testing.T) {
	p := sitesPair(t)
	s := p.sites(t, 2*time.Second)
	add(t, s, direct4, real4)
	was := p.goes(t, p.dev, direct4, aroundTunnel4+" "+real4)
	time.Sleep(3 * time.Second) //nolint:forbidigo // the kernel's own clock
	if was.echoes() {
		t.Error("a connection goes on around the tunnel")
	}
	p.goes(t, p.dev, direct4, byTunnel4+" "+direct4)
	if _, who := open(t, p.dev, direct4, "eth0"); who != "no connection" {
		t.Errorf("by eth0: %s", who)
	}
}

// The kill switch and the guard let a direct site out, for a container as for the device.
func TestADirectSitePassesTheKillSwitch(t *testing.T) {
	p := sitesPair(t)
	client := p.behind(t)
	s := p.sites(t, time.Minute)
	add(t, s, direct4, real4)
	add(t, s, direct6, real6)
	up := firewall.KillSwitchRules{TUN: "thinkpol0", Mark: routetable.Mark, Allow: set(t, entry4+"/32", entry6+"/128")}
	if err := p.killSwitch(t).Apply(context.Background(), up); err != nil {
		t.Fatal(err)
	}
	for _, from := range []string{p.dev, client} {
		p.goes(t, from, direct4, aroundTunnel4+" "+real4)
		p.goes(t, from, direct6, aroundTunnel6+" "+real6)
		for _, to := range []string{tunnelled4, tunnelled6} {
			if _, who := open(t, from, to, ""); strings.Contains(who, aroundTunnel4) || strings.Contains(who, aroundTunnel6) {
				t.Errorf("from %s to %s: %s", from, to, who)
			}
		}
	}
	if _, who := open(t, p.dev, real4, "eth0"); who != "no connection" {
		t.Errorf("the real address by eth0: %s", who)
	}
}

// What [firewall.SitesAnswered] is about.
func TestAStrictReversePathNeedsTheMark(t *testing.T) {
	p := sitesPair(t)
	add(t, p.sites(t, time.Minute), direct4, real4)
	sysctl(t, p.dev, "net.ipv4.conf.eth0.rp_filter=0") // the kernel takes the larger one, and some systems begin with 2
	for _, c := range []struct {
		filter, mark string
		works        bool
	}{{"0", "0", true}, {"2", "0", true}, {"1", "0", false}, {"1", "1", true}} {
		sysctl(t, p.dev, "net.ipv4.conf.all.rp_filter="+c.filter, "net.ipv4.conf.all.src_valid_mark="+c.mark)
		if _, who := open(t, p.dev, direct4, ""); (who == aroundTunnel4+" "+real4) != c.works {
			t.Errorf("rp_filter %s, src_valid_mark %s: %s", c.filter, c.mark, who)
		}
	}
}

func TestTheProbeForSitesLeavesNothing(t *testing.T) {
	p := newPair(t)
	inNS(t, p.dev, func() {
		if err := firewall.SitesSupported(); err != nil {
			t.Error(err)
		}
	})
	if left := p.table(t); left != "" {
		t.Errorf("left: %s", left)
	}
}
