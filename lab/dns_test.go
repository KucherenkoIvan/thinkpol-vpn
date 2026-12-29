//go:build lab

package lab_test

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestDNSFollowsTheRules runs the DNS lab map (lab/maps/dns.yaml) with two
// resolvers out in the world on the internet node: the devices' domestic
// one (the "ISP's"), and the exit's upstream. device-a's OS resolves
// through /etc/resolv.conf, device-b's through systemd-resolved; server-1
// is the chain's exit. Overlay names resolve, direct names are asked of
// the domestic resolver, every other name leaves through the exit only,
// and stopping puts the OS's configuration back, after a crash too.
func TestDNSFollowsTheRules(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, internetTopology)
	server, devA, devB, inet := l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB), l.Node(lab.Internet)
	inetIP := inet.IPv4(lab.NetServers)
	domestic, foreign := startResolvers(t, l)

	space, v1 := buildDNSMap(t, inet, server, devA, devB)
	s4, _ := space.overlay(1)
	a4, _ := space.overlay(2)
	b4, b6 := space.overlay(3)

	exit := startServerExit(t, server, inetIP, v1, netip.PrefixFrom(inetIP, 24).Masked())

	parent := t // the exit outlives the subtests
	t.Run("resolv.conf", func(t *testing.T) {
		// The OS's own search domain is one the rules send direct: a name
		// that fails must never be retried under it.
		original := string(osResolvConf(inetIP))
		devA.WriteFile(t, "/etc/resolv.conf", []byte(original))
		capture := devA.Capture(t, "")
		up := startUp(t, devA)
		waitLog(t, up, "the system resolves through the node")
		ping(t, devA, s4)
		conf := devA.MustExec(t, "cat", "/etc/resolv.conf")
		if !strings.Contains(conf, "nameserver "+a4.String()+"\n") || !strings.Contains(conf, "\nsearch lab.tpol.internal\n") {
			t.Errorf("resolv.conf while connected:\n%s", conf)
		}

		mustResolve(t, devA, "device-b.lab.tpol.internal", false, b4.String())
		mustResolve(t, devA, "device-b.lab.tpol.internal", true, b6.String())
		mustResolve(t, devA, "server-1.lab.tpol.internal", false, s4.String())
		mustResolve(t, devA, "device-b.lab.thinkpol.internal", false, b4.String())
		wantNoAnswer(t, devA, "device-b.lab.internal.", "a peer's name in neither zone")
		mustReachSite(t, devA, "www.direct.test", domesticA, devA.IPv4(lab.NetDevices))
		mustReachSite(t, devA, "www.direct.test", domesticAAAA, devA.IPv6(lab.NetDevices))
		mustResolve(t, devA, "www.tunnel.test", false, foreignA)
		mustResolve(t, devA, "www.tunnel.test", true, foreignAAAA)
		wantNoAnswer(t, devA, "blocked.test", "a blocked name")
		wantNoAnswer(t, devA, "device-c.lab.tpol.internal.", "a name the map doesn't have")

		// With the exit down, a tunnel-bound name fails: it is never
		// retried under a search domain, nor asked of anyone else.
		if err := exit.Stop(); err != nil {
			t.Errorf("the exit: %v", err)
		}
		wantNoAnswer(t, devA, "down.tunnel.test", "a tunnel-bound name with the exit down")
		exit = startServerExit(parent, server, inetIP, v1, netip.PrefixFrom(inetIP, 24).Masked())

		if err := capture.Complete(); err != nil {
			t.Fatal(err)
		}
		noLeaks(t, capture.Stop(), inetIP)

		// A crash leaves the managed file, the original inside it; the
		// next run starts from it, and stopping puts the original back.
		devA.MustExec(t, "pkill", "-KILL", "-f", "thinkpol up")
		<-up.Done()
		if conf := devA.MustExec(t, "cat", "/etc/resolv.conf"); conf == original {
			t.Fatal("the crash test proves nothing: resolv.conf was restored")
		}
		up = startUp(t, devA)
		waitLog(t, up, "the system resolves through the node")
		mustResolve(t, devA, "www.tunnel.test", false, foreignA)
		if err := up.Stop(); err != nil {
			t.Errorf("thinkpol up: %v\n%s", err, up.Output())
		}
		if conf := devA.MustExec(t, "cat", "/etc/resolv.conf"); conf != original {
			t.Errorf("resolv.conf after stopping:\n%s\nwant\n%s", conf, original)
		}
	})

	t.Run("systemd-resolved", func(t *testing.T) {
		link := devB.Interface(lab.NetDevices)
		startResolved(t, devB, inetIP)
		mustResolve(t, devB, "before.direct.test", false, domesticA)

		capture := devB.Capture(t, "")
		up := startUp(t, devB)
		waitLog(t, up, "the system resolves through the node")
		ping(t, devB, s4)
		if out := devB.MustExec(t, "resolvectl", "domain", "thinkpol0"); !strings.Contains(out, "~.") || !strings.Contains(out, " lab.tpol.internal") || !strings.Contains(out, "~lab.thinkpol.internal") {
			t.Errorf("resolved's domains for the TUN: %s", out)
		}
		mustResolve(t, devB, "device-a.lab.tpol.internal", false, a4.String())
		mustReachSite(t, devB, "www.direct.test", domesticA, devB.IPv4(lab.NetDevices))
		mustReachSite(t, devB, "www.direct.test", domesticAAAA, devB.IPv6(lab.NetDevices))
		mustResolve(t, devB, "www2.tunnel.test", false, foreignA)
		if err := capture.Complete(); err != nil {
			t.Fatal(err)
		}
		noLeaks(t, capture.Stop(), inetIP)

		// A domain on the physical link takes its names past the TUN: the
		// device says DNS isn't protected, and says so no longer once it
		// goes.
		if st, err := readStatus(devB, execTimeout); err != nil {
			t.Fatal(err)
		} else if err := st.check(noProblem("dns_not_protected")); err != nil {
			t.Fatalf("before any other domain: %v", err)
		}
		devB.MustExec(t, "resolvectl", "domain", link, "~example.org")
		waitStatusFor(t, devB, 30*time.Second, nil, problem("dns_not_protected"))
		devB.MustExec(t, "resolvectl", "domain", link, "")
		waitStatusFor(t, devB, 30*time.Second, nil, noProblem("dns_not_protected"))

		if err := up.Stop(); err != nil {
			t.Errorf("thinkpol up: %v\n%s", err, up.Output())
		}
		ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
		defer cancel()
		// Only resolvectl's own refusal, naming the link, shows resolved
		// dropped the TUN; any other failure shows nothing.
		if out, err := devB.Exec(ctx, "resolvectl", "dns", "thinkpol0"); err == nil {
			t.Errorf("resolved still has the TUN: %s", out.Stdout)
		} else if out.ExitCode != 1 || !strings.Contains(out.Stderr, `Failed to resolve interface "thinkpol0"`) {
			t.Errorf("resolvectl dns thinkpol0 says nothing about the TUN: %v", err)
		}
		if conf := devB.MustExec(t, "cat", "/etc/resolv.conf"); !strings.HasPrefix(conf, "nameserver 127.0.0.53\n") {
			t.Errorf("resolv.conf was touched:\n%s", conf)
		}

		// A failed first read: the agent's own read of the system's
		// resolvers fails while resolved's uplink file is missing, the
		// status says the direct upstreams are stale until a read works,
		// and resolved's watch makes that read when the file is written
		// again.
		devB.MustExec(t, "rm", "/run/systemd/resolve/resolv.conf")
		up2 := startUp(t, devB)
		waitLog(t, up2, "the system resolves through the node")
		waitStatusFor(t, devB, 30*time.Second, nil, problem("dns_upstreams_stale"))
		link = devB.Interface(lab.NetDevices)
		devB.MustExec(t, "resolvectl", "dns", link, "")
		devB.MustExec(t, "resolvectl", "dns", link, inetIP.String())
		waitStatusFor(t, devB, 30*time.Second, nil, noProblem("dns_upstreams_stale"))
		// The staleness cleared because the read was told: a direct name
		// goes to the domestic resolver again.
		mustReachSite(t, devB, "www.direct.test", domesticA, devB.IPv4(lab.NetDevices))
		if err := up2.Stop(); err != nil {
			t.Errorf("thinkpol up: %v\n%s", err, up2.Output())
		}

		// Mode lan: the system asks the node for the space's names alone,
		// so a name in neither zone is asked of the node itself.
		up3 := startUp(t, devB, "-mode", "lan")
		waitLog(t, up3, "the system asks the node for the space's names alone")
		mustResolve(t, devB, "device-a.lab.tpol.internal", false, a4.String())
		mustResolve(t, devB, "device-a.lab.thinkpol.internal", false, a4.String())
		mustAsk(t, devB, b4, "device-a.lab.internal", "NXDOMAIN aa")
		if err := up3.Stop(); err != nil {
			t.Errorf("thinkpol up: %v\n%s", err, up3.Output())
		}
	})

	tunnelNamesAskedOnlyOfTheExit(t, domestic, foreign, server)
}

// TestDNSFollowsTheRulesOnAServerExit is the R4 leak check with the exit
// running closed off: its resolver asks its upstream on the internet
// node, and the foreign resolver sees the queries from the exit's own
// address. device-a resolves tunnel-bound names through it and leaks
// nothing; the domestic resolver is never asked a tunnel or overlay name.
func TestDNSFollowsTheRulesOnAServerExit(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, internetTopology)
	server, devA, inet := l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.Internet)
	inetIP := inet.IPv4(lab.NetServers)
	domestic, foreign := startResolvers(t, l)

	space, v1 := buildDNSMap(t, inet, server, devA)
	s4, _ := space.overlay(1)

	upstreamNet := netip.PrefixFrom(inetIP, 24).Masked()
	exit := startServerExit(t, server, inetIP, v1, upstreamNet)

	devA.WriteFile(t, "/etc/resolv.conf", osResolvConf(inetIP))
	capture := devA.Capture(t, "")
	up := startUp(t, devA)
	waitLog(t, up, "the system resolves through the node")
	ping(t, devA, s4)

	mustResolve(t, devA, "www.tunnel.test", false, foreignA)
	mustResolve(t, devA, "www.tunnel.test", true, foreignAAAA)
	mustReachSite(t, devA, "www.direct.test", domesticA, devA.IPv4(lab.NetDevices))
	mustReachSite(t, devA, "www.direct.test", domesticAAAA, devA.IPv6(lab.NetDevices))
	mustResolve(t, devA, "server-1.lab.tpol.internal", false, s4.String())
	wantNoAnswer(t, devA, "blocked.test", "a blocked name")
	if err := capture.Complete(); err != nil {
		t.Fatal(err)
	}
	noLeaks(t, capture.Stop(), inetIP)

	// The negative control: the same restart with the exit's egress
	// closed. The readiness probe asks the exit's resolver itself: a
	// server with egress holds no overlay names, so its authoritative
	// NXDOMAIN says the tunnel and the resolver are up. A fresh direct
	// name proves the device's own resolver is alive, not the tunnel.
	// Each phase resolves names never asked before: the resolvers cache
	// answers for 60 s. The positive control repeats the restart with
	// the egress allowed.
	restartExit := func(egressAllowed netip.Prefix) {
		if err := exit.Stop(); err != nil {
			t.Fatalf("the exit: %v\n%s", err, exit.Output())
		}
		exit = startServerExit(t, server, inetIP, v1, egressAllowed)
		ping(t, devA, s4)
		mustAsk(t, devA, s4, "server-1.lab.tpol.internal", "NXDOMAIN aa")
	}
	restartExit(netip.Prefix{})
	waitLog(t, exit, `worker space=\S+ .*no upstream to ask: the egress refuses`)
	if refused := regexp.MustCompile(`refuses the upstream.*upstream=` + regexp.QuoteMeta(inetIP.String()) + `:5353`); !refused.MatchString(exit.Output()) {
		t.Errorf("the exit didn't report refusing %s:5353:\n%s", inetIP, exit.Output())
	}
	waitStatusFor(t, server, 30*time.Second, nil, problem("dns_upstream_refused"))
	wantNoAnswer(t, devA, "www2.tunnel.test", "a tunnel-bound name with the resolver's upstream refused")
	mustReachSite(t, devA, "www3.direct.test", domesticA, devA.IPv4(lab.NetDevices))
	restartExit(upstreamNet)
	mustResolve(t, devA, "www4.tunnel.test", false, foreignA)
	// The resolver's log is ordered: once the positive control's query
	// reached the foreign resolver, the absence of www2 says it never
	// saw the refused name.
	lab.Eventually(t, 30*time.Second, func() error {
		if out := foreign.Output(); !strings.Contains(out, "www4") {
			return fmt.Errorf("the foreign resolver never saw www4:\n%s", out)
		}
		return nil
	})
	if out := foreign.Output(); strings.Contains(out, "www2") {
		t.Errorf("the foreign resolver saw www2:\n%s", out)
	}
	tunnelNamesAskedOnlyOfTheExit(t, domestic, foreign, server)

	if err := up.Stop(); err != nil {
		t.Errorf("thinkpol up: %v\n%s", err, up.Output())
	}
	if err := exit.Stop(); err != nil {
		t.Errorf("the exit: %v\n%s", err, exit.Output())
	}
}

// TestASilentUpstreamDoesNotStopNames: an exit node has two upstreams. While the
// first is silent (stopped, so nothing refuses the question either) a device's
// names are answered, only the first of them late, and health has nothing to say.
// With both silent the device and the exit node say so, until names are back.
func TestASilentUpstreamDoesNotStopNames(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, internetTopology)
	server, devA, inet := l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.Internet)
	inetIP := inet.IPv4(lab.NetServers)
	startResolvers(t, l)
	second := inet.Start(t, "labdns", "-listen", ":5354", "-a", foreignA)
	waitLog(t, second, "listening on :5354/udp")

	space, v1 := buildDNSMap(t, inet, server, devA)
	s4, _ := space.overlay(1)
	a4, _ := space.overlay(2)
	configure(t, server, fmt.Sprintf(`{"egress": {"dns_upstream": ["%s:5353", "%[1]s:5354"]}}`, inetIP),
		egressTo(netip.PrefixFrom(inetIP, 24).Masked()))
	exit := startUp(t, server)
	waitLog(t, exit, workerApplied(v1))
	devA.WriteFile(t, "/etc/resolv.conf", osResolvConf(inetIP))
	up := startUp(t, devA)
	waitLog(t, up, "the system resolves through the node")
	ping(t, devA, s4)
	mustResolve(t, devA, "www.tunnel.test", false, foreignA)

	signal := func(sig, port string) { inet.MustExec(t, "pkill", "-"+sig, "-f", "labdns -listen :"+port) }
	// Asked of the node itself, once, so no retry of the OS's hides a failure.
	ask := func(name, timeout string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
		defer cancel()
		res, err := devA.Exec(ctx, "labdns", "-server", a4.String()+":53", "-query", name, "-timeout", timeout)
		return strings.TrimSpace(res.Stdout), err
	}
	// NOERROR with anything but the upstreams' address is an answer all the same, and a wrong one.
	answered := func(got string, err error) bool {
		ok := err == nil && strings.HasPrefix(got, "NOERROR")
		if ok && got != "NOERROR "+foreignA {
			t.Errorf("the node answers %q", got)
		}
		return ok
	}
	// More questions than were asked before, all at once.
	const many = 24
	askMany := func(prefix string) (n int) {
		answers := make(chan bool, many)
		for i := range many {
			go func() {
				got, err := ask(fmt.Sprintf("%s%d.tunnel.test", prefix, i), "10s")
				answers <- answered(got, err)
			}()
		}
		for range many {
			if <-answers {
				n++
			}
		}
		return n
	}

	signal("STOP", "5353")
	if got, err := ask("first.tunnel.test", "6s"); !answered(got, err) {
		t.Errorf("the first name with a silent upstream: %q, %v", got, err)
	}
	// Less than the exit node waits for a silent upstream; the links lose packets, so
	// one of a few names is enough.
	for i := 0; ; i++ {
		got, err := ask(fmt.Sprintf("next%d.tunnel.test", i), "1500ms")
		if answered(got, err) {
			break
		}
		if i == 3 {
			t.Errorf("the next names: %q, %v", got, err)
			break
		}
	}
	if n := askMany("one-silent"); n < many-1 { // both tries of one may be lost
		t.Errorf("%d of %d names answered with one upstream silent", n, many)
	}
	for _, n := range []*lab.Node{devA, server} {
		checkStatus(t, n, noProblem("dns_no_answer"))
	}

	// The names answered so far leave the last minute while these are asked.
	signal("STOP", "5354")
	silent := time.Now()
	for i := 0; ; i++ {
		if n := askMany(fmt.Sprintf("both-silent%d-", i)); n != 0 {
			t.Fatalf("%d names answered with both upstreams silent", n)
		}
		_, errA := statusWithin(devA, time.Second, nil, problem("dns_no_answer"))
		_, errS := statusWithin(server, time.Second, nil, problem("dns_no_answer"))
		if errA == nil && errS == nil {
			break
		}
		if time.Since(silent) > time.Minute {
			t.Fatalf("a minute with both upstreams silent: the device: %v; the exit node: %v", errA, errS)
		}
	}

	signal("CONT", "5353")
	signal("CONT", "5354")
	back := time.Now()
	for i := 0; ; i++ {
		askMany(fmt.Sprintf("back%d-", i))
		_, errA := statusWithin(devA, time.Second, nil, noProblem("dns_no_answer"))
		_, errS := statusWithin(server, time.Second, nil, noProblem("dns_no_answer"))
		if errA == nil && errS == nil {
			break
		}
		if time.Since(back) > 70*time.Second {
			t.Fatalf("names are back: the device: %v; the exit node: %v", errA, errS)
		}
	}
}
