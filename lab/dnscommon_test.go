//go:build lab

package lab_test

import (
	"bytes"
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// Answers of the two resolvers out in the world: an answer says which one
// it came from.
const (
	domesticA    = "198.51.100.53"
	domesticAAAA = "2001:db8:d::53"
	foreignA     = "203.0.113.53"
	foreignAAAA  = "2001:db8:f::53"
)

// siteRanges are where a computer's resolver has the addresses from that stand for sites.
var siteRanges = []netip.Prefix{netip.MustParsePrefix("240.0.0.0/5"), netip.MustParsePrefix("2001:2::/48")}

func isSite(a netip.Addr) bool {
	return slices.ContainsFunc(siteRanges, func(r netip.Prefix) bool { return r.Contains(a) })
}

// whereSite says which address it was reached at, and from which.
const (
	wherePort = 8090
	whereSite = `user root;
worker_processes 1;
pid /tmp/where.pid;
error_log stderr;
events {}
http {
  access_log off;
  server {
    listen 8090;
    listen [::]:8090;
    location / { return 200 "$server_addr $remote_addr\n"; }
  }
}
`
)

func startWhere(t *testing.T, inet *lab.Node) {
	t.Helper()
	inet.WriteFile(t, "/tmp/where.conf", []byte(whereSite))
	inet.MustExec(t, "nginx", "-c", "/tmp/where.conf")
}

// startResolvers starts the two resolvers out in the world on the internet
// node: the devices' domestic one on :53, the exit's upstream on :5353.
// What the domestic one answers with is the internet node's, whereSite's.
func startResolvers(t *testing.T, l *lab.Lab) (domestic, foreign *lab.Process) {
	t.Helper()
	inet, router := l.Node(lab.Internet), l.Node(lab.Router)
	inet.MustExec(t, "ip", "addr", "add", domesticA+"/32", "dev", "lo")
	inet.MustExec(t, "ip", "addr", "add", domesticAAAA+"/128", "dev", "lo")
	router.MustExec(t, "ip", "route", "add", domesticA, "via", inet.IPv4(lab.NetServers).String())
	router.MustExec(t, "ip", "-6", "route", "add", domesticAAAA, "via", inet.IPv6(lab.NetServers).String())
	startWhere(t, inet)
	domestic = inet.Start(t, "labdns", "-listen", ":53", "-a", domesticA, "-aaaa", domesticAAAA)
	foreign = inet.Start(t, "labdns", "-listen", ":5353", "-a", foreignA, "-aaaa", foreignAAAA)
	waitLog(t, domestic, "listening on :53/udp")
	waitLog(t, foreign, "listening on :5353/udp")
	return domestic, foreign
}

// buildDNSMap builds the DNS space's map (lab/maps/dns.yaml) and installs
// it on server and the given devices; it returns the space and the map's
// version.
func buildDNSMap(t *testing.T, builder, server *lab.Node, devices ...*lab.Node) (*m0Space, string) {
	t.Helper()
	space := newM0Space(t, builder, server)
	space.spec = "/src/lab/maps/dns.yaml"
	envelope, v1 := space.build(t)
	for _, n := range append([]*lab.Node{server}, devices...) {
		space.install(t, n, n.Name, envelope)
	}
	return space, v1
}

// osResolvConf is a device's original /etc/resolv.conf for the DNS tests:
// the domestic resolver, with a search domain the rules send direct.
func osResolvConf(resolver netip.Addr) []byte {
	return []byte("nameserver " + resolver.String() + "\nsearch direct.test\noptions timeout:2 attempts:3\n")
}

// startServerExit starts server as an exit that runs closed off: its resolver runs
// in the worker and asks upstream's :5353. The lab's addresses are
// private, which the worker's egress refuses unless egressAllowed covers
// them; the zero Prefix covers none.
func startServerExit(t *testing.T, server *lab.Node, upstream netip.Addr, version string, egressAllowed netip.Prefix) *lab.Process {
	t.Helper()
	over := []string{fmt.Sprintf(`{"egress": {"dns_upstream": ["%s:5353"]}}`, upstream)}
	if egressAllowed.IsValid() {
		over = append(over, egressTo(egressAllowed))
	}
	configure(t, server, over...)
	exit := startUp(t, server)
	waitLog(t, exit, workerApplied(version))
	return exit
}

// tunnelNamesAskedOnlyOfTheExit checks the two resolvers' logs: the
// foreign one was asked the tunnel's names by the exit, the domestic one
// never a tunnel or overlay name.
func tunnelNamesAskedOnlyOfTheExit(t *testing.T, domestic, foreign *lab.Process, exit *lab.Node) {
	t.Helper()
	if out := foreign.Output(); !strings.Contains(out, "query www.tunnel.test. A from "+exit.IPv4(lab.NetServers).String()) {
		t.Errorf("the exit's upstream wasn't asked for the tunnel's names by the exit:\n%s", out)
	}
	for _, line := range strings.Split(domestic.Output(), "\n") {
		if strings.Contains(line, "tunnel") || strings.Contains(line, "internal") || strings.Contains(line, "blocked") {
			t.Errorf("the domestic resolver was asked: %s", line)
		}
	}
}

// resolve asks the node's OS resolver (glibc, through /etc/resolv.conf)
// for a name's address of one family. Polls use it: every failure is
// retried alike; one-shot "no answer" checks use wantNoLookup.
func resolve(n *lab.Node, name string, v6 bool) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db := "ahostsv4"
	if v6 {
		db = "ahostsv6"
	}
	res, err := n.Exec(ctx, "getent", db, name)
	if err != nil {
		return "", err
	}
	f := strings.Fields(res.Stdout)
	if len(f) == 0 {
		return "", fmt.Errorf("getent %s %s: nothing", db, name)
	}
	return f[0], nil
}

// wantNoAnswer fails unless name has no IPv4 answer on n (wantNoLookup).
func wantNoAnswer(t *testing.T, n *lab.Node, name, what string) {
	t.Helper()
	wantNoLookup(t, n, what+" ("+name+")", "getent", "ahostsv4", name)
}

// wantNoLookup runs a lookup on n whose last step is getent and fails
// unless getent itself found nothing (getentNotFound): an answer is a
// failed check, any other failure an unknown state that fails at once.
func wantNoLookup(t *testing.T, n *lab.Node, what string, args ...string) {
	t.Helper()
	res, err := execResult(n, execTimeout, args...)
	switch {
	case err == nil:
		t.Errorf("%s resolved:\n%s", what, res.Stdout)
	case !getentNotFound(res):
		t.Fatalf("checking %s: %v\n%s", what, err, res.Stderr)
	}
}

// startResolved makes n resolve through systemd-resolved (and its D-Bus),
// with dns as the server of n's devices-network link.
func startResolved(t *testing.T, n *lab.Node, dns netip.Addr) {
	t.Helper()
	link := n.Interface(lab.NetDevices)
	n.WriteFile(t, "/etc/resolv.conf", []byte("nameserver 127.0.0.53\noptions edns0 trust-ad\nsearch .\n"))
	n.MustExec(t, "sh", "-ec", "mkdir -p /run/dbus && dbus-daemon --system --fork")
	n.Start(t, "/lib/systemd/systemd-resolved")
	lab.Eventually(t, 30*time.Second, func() error {
		_, err := execRead(n, pollTimeout, "resolvectl", "dns", link, dns.String())
		return err
	})
}

// mustResolve resolves through the node's OS resolver until the name
// answers with want (a new or changed answer can take a poll to appear).
func mustResolve(t *testing.T, n *lab.Node, name string, v6 bool, want string) {
	t.Helper()
	lab.Eventually(t, 60*time.Second, func() error {
		got, err := resolve(n, name, v6)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("%s resolves to %s, want %s", name, got, want)
		}
		return nil
	})
}

// mustReachSite is mustResolve for a name that a rule decides on a computer: its OS resolver has
// an address that stands for the site, by which a connection gets to real, as from.
func mustReachSite(t *testing.T, n *lab.Node, name, real string, from netip.Addr) (site netip.Addr) {
	t.Helper()
	lab.Eventually(t, 60*time.Second, func() error {
		got, err := resolve(n, name, netip.MustParseAddr(real).Is6())
		if err != nil {
			return err
		}
		if site, err = netip.ParseAddr(got); err != nil || !isSite(site) {
			return fmt.Errorf("%s resolves to %s, which stands for no site (%v)", name, got, err)
		}
		_, out, err := curlFrom(n, 10*time.Second, "-g", "http://"+netip.AddrPortFrom(site, wherePort).String())
		if want := real + " " + from.String(); err != nil || strings.TrimSpace(out) != want {
			return fmt.Errorf("%s by %s is %q, %v; want %q", name, site, out, err, want)
		}
		return nil
	})
	return site
}

// mustAsk asks name of a resolver at resolver's :53 directly (labdns's
// client mode, so the node's own resolver and its cache stay out of it)
// until the answer is want, an error counting as a retry.
func mustAsk(t *testing.T, n *lab.Node, resolver netip.Addr, name, want string) {
	t.Helper()
	lab.Eventually(t, 30*time.Second, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), pollTimeout)
		defer cancel()
		res, err := n.Exec(ctx, "labdns", "-server", resolver.String()+":53", "-query", name)
		if err != nil {
			return fmt.Errorf("%w\n%s", err, res.Stdout)
		}
		if got := strings.TrimSpace(res.Stdout); got != want {
			return fmt.Errorf("%s asked of %s answered %q, want %q", name, resolver, got, want)
		}
		return nil
	})
}

// noLeaks checks what a device's physical side carried: DNS only to and
// from the domestic resolver, only for names the rules send direct, and no
// tunnel-bound or overlay name in the clear in any packet, nor an address that stands for a site.
func noLeaks(t *testing.T, packets []lab.Packet, domestic netip.Addr) {
	t.Helper()
	direct := 0
	for _, p := range packets {
		if p.Network != lab.NetDevices {
			continue // the TUN: inside the tunnel
		}
		if isSite(p.Src) || isSite(p.Dst) {
			t.Errorf("a site's address on the physical network: %v → %v", p.Src, p.Dst)
		}
		for _, secret := range []string{"tunnel", "internal", "blocked"} {
			if bytes.Contains(p.Payload, []byte(secret)) {
				t.Errorf("a %q name in the clear: %v:%d → %v:%d", secret, p.Src, p.SrcPort, p.Dst, p.DstPort)
			}
		}
		if p.SrcPort != 53 && p.DstPort != 53 && p.SrcPort != 5353 && p.DstPort != 5353 {
			continue
		}
		if p.Outgoing && p.Dst != domestic || !p.Outgoing && p.Src != domestic {
			t.Errorf("DNS with someone but the domestic resolver: %v:%d → %v:%d", p.Src, p.SrcPort, p.Dst, p.DstPort)
		}
		if p.Outgoing && bytes.Contains(p.Payload, []byte("direct")) {
			direct++
		}
	}
	if direct == 0 {
		t.Error("no direct name was asked of the domestic resolver: the capture proves nothing")
	}
}
