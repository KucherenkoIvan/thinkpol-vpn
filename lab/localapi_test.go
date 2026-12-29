//go:build lab

package lab_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// Local users in the lab nodes: alice is in the thinkpol group, mallory
// isn't.
const (
	apiGID     = "2000"
	aliceUID   = "2001"
	malloryUID = "2002"
)

// as runs the CLI as a local user: root ("") or uid with only the groups
// given.
func as(uid string, groups string, args ...string) []string {
	cli := append([]string{"/opt/thinkpol/bin/thinkpol"}, args...)
	if uid == "" {
		return cli
	}
	if groups == "" {
		return append([]string{"setpriv", "--reuid", uid, "--regid", uid, "--clear-groups"}, cli...)
	}
	return append([]string{"setpriv", "--reuid", uid, "--regid", uid, "--groups", groups}, cli...)
}

func cli(t *testing.T, n *lab.Node, args []string) (lab.Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return n.Exec(ctx, args...)
}

// TestLocalAPI drives running nodes with the CLI over the local API:
// connect and disconnect a device, read its status and log, and check who
// may do what: root everything, the thinkpol group all but the log, anyone
// else nothing. No status shows a public address or a key.
func TestLocalAPI(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, twoDeviceTopology)
	server, devA, devB := l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB)
	space := newM0Space(t, l.Node(lab.Router), server)
	envelope, _ := space.build(t)
	nodes := map[string]*lab.Node{"server-1": server, "device-a": devA, "device-b": devB}
	for name, n := range nodes {
		space.install(t, n, name, envelope)
		n.MustExec(t, "groupadd", "-g", apiGID, "thinkpol")
	}
	// Secrets and public addresses no status may show.
	var secrets []string
	for name, n := range nodes {
		keys, err := nodeKeySecrets(func(file string) string { return n.MustExec(t, "cat", spaceDir+"/"+file) })
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		secrets = append(secrets, keys...)
		var addrs int
		for _, net := range []string{lab.NetServers, lab.NetDevices} {
			if a, ok := addrOn(n, net); ok {
				secrets = append(secrets, a...)
				addrs += len(a)
			}
		}
		if addrs == 0 {
			t.Fatalf("%s: no public address to look for", name)
		}
	}
	clean := func(t *testing.T, what, out string) {
		t.Helper()
		for _, s := range secrets {
			if strings.Contains(out, s) {
				t.Errorf("%s shows %s:\n%s", what, s, out)
			}
		}
	}

	// device-a has a socket directory left from an earlier run, with the
	// wrong mode and group: it is fixed. device-b's API can't serve (its
	// directory is someone else's): its VPN runs all the same.
	devA.MustExec(t, "install", "-d", "-m", "2777", "/run/thinkpol-api")
	devB.MustExec(t, "install", "-d", "-m", "755", "-o", malloryUID, "/run/foreign-api")
	up := map[string]*lab.Process{
		"server-1": startUp(t, server),
		"device-a": startUp(t, devA, "-connect=false"),
		"device-b": startUp(t, devB, "-api-socket", "/run/foreign-api/api.sock"),
	}
	waitLog(t, up["server-1"], workerApplied(""))
	waitStatus(t, devA, closedOff(false))
	s4, s6 := space.overlay(1)
	b4, _ := space.overlay(3)

	t.Run("an API that can't serve leaves the VPN up", func(t *testing.T) {
		waitLog(t, up["device-b"], `level=ERROR msg="the local API is down`)
		ping(t, devB, s4)
		// Only the CLI's own service_down (EX_UNAVAILABLE) shows nothing
		// serves there; the CLI prints it after "thinkpol status: ", and
		// its wording begins with the prefix errors.go documents.
		if res, err := cli(t, devB, as("", "", "status", "-socket", "/run/foreign-api/api.sock")); err == nil {
			t.Fatal("status from an API that can't serve")
		} else if res.ExitCode != 69 || !strings.Contains(res.Stderr, "thinkpol status: the thinkpol service") {
			t.Fatalf("status from an API that can't serve: %v\n%s%s", err, res.Stdout, res.Stderr)
		}
	})

	t.Run("the socket's directory admits root and the group", func(t *testing.T) {
		for _, n := range []*lab.Node{server, devA} {
			lab.Eventually(t, 30*time.Second, func() error {
				_, err := execRead(n, pollTimeout, "test", "-S", "/run/thinkpol-api/api.sock")
				return err
			})
			if got := n.MustExec(t, "stat", "-c", "%a %U %G", "/run/thinkpol-api", "/run/thinkpol-api/api.sock"); got != "750 root thinkpol\n660 root thinkpol\n" {
				t.Errorf("%s: %q", n.Name, got)
			}
		}
	})

	t.Run("a device starts disconnected and connects", func(t *testing.T) {
		res, err := cli(t, devA, as(aliceUID, apiGID, "status"))
		if err != nil {
			t.Fatalf("%v\n%s", err, res.Stdout)
		}
		checkStatus(t, devA, tunnelStopped)
		noPing(t, devA, "-c", "2", "-W", "1", s4.String())
		res, err = cli(t, devA, as(aliceUID, apiGID, "connect"))
		if err != nil {
			t.Fatalf("connect: %v\n%s", err, res.Stdout)
		}
		checkStatus(t, devA, tunnelRunning)
		ping(t, devA, s4)
		ping(t, devA, s6)
		ping(t, devA, b4)
		// The lab's WireGuard runs its timers sped up, and with them the
		// exit handshake deadline health reads (1.5 s at a factor of 10):
		// a rekey under load can flip health for a moment.
		waitStatusFor(t, devA, 30*time.Second, nil, health("ok"), reach(1, 1), activeLink("udp"), func(st nodeStatus) error {
			for _, p := range st.DataPlane.Peers {
				if p.LastHandshake != nil {
					return nil
				}
			}
			return errors.New("no peer with a handshake")
		})
		res, err = cli(t, devA, as(aliceUID, apiGID, "status"))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("device-a, all up:\n%s", res.Stdout)
		clean(t, "device-a's status", res.Stdout)
		res, err = cli(t, devA, as("", "", "status", "-json"))
		if err != nil {
			t.Fatalf("json: %v\n%s", err, res.Stdout)
		}
		clean(t, "device-a's JSON status", res.Stdout)
	})

	t.Run("anyone else is denied", func(t *testing.T) {
		for _, cmd := range [][]string{{"status"}, {"connect"}, {"disconnect"}, {"logs"}} {
			for name, groups := range map[string]string{"no groups": "", "another group": "2003"} {
				res, err := cli(t, devA, as(malloryUID, groups, cmd...))
				if err == nil || !strings.Contains(res.Stderr, "permission denied") {
					t.Errorf("mallory (%s) %v: %v\n%s%s", name, cmd, err, res.Stdout, res.Stderr)
				}
			}
		}
		ping(t, devA, s4) // still connected
	})

	t.Run("the log is root's", func(t *testing.T) {
		// The wording may change but for its prefix; the code, in the
		// log below, says which refusal it was.
		res, err := cli(t, devA, as(aliceUID, apiGID, "logs"))
		if err == nil || !strings.Contains(res.Stderr, "permission denied") {
			t.Fatalf("alice read the log: %v\n%s", err, res.Stdout)
		}
		res, err = cli(t, devA, as("", "", "logs", "-n", "1000"))
		if err != nil || !strings.Contains(res.Stdout, `msg="tunnel running"`) {
			t.Fatalf("root: %v\n%s", err, res.Stdout)
		}
		// The refusal above, logged with alice's uid and the group checked.
		if !strings.Contains(res.Stdout, `msg="local API call refused"`) || !strings.Contains(res.Stdout, "refusal=root_only") || !strings.Contains(res.Stdout, "uid="+aliceUID+" ") || !strings.Contains(res.Stdout, "group="+apiGID) || !strings.Contains(res.Stdout, "needs=admin") {
			t.Fatalf("no refusal line for alice:\n%s", res.Stdout)
		}
	})

	t.Run("the group sets the split tunnel, the service stores it", func(t *testing.T) {
		// The M0 map has no chain to build "off" from: the choice
		// is kept and enforced failing closed, and the CLI says so.
		res, err := cli(t, devA, as(aliceUID, apiGID, "split-tunnel", "off"))
		if err == nil || !strings.Contains(res.Stderr, "enforced failing closed") {
			t.Fatalf("preset: %v\n%s%s", err, res.Stdout, res.Stderr)
		}
		if got := devA.MustExec(t, "stat", "-c", "%a %U", dataDir+"/space/preferences.pb"); got != "600 root\n" {
			t.Errorf("preferences.pb: %q", got)
		}
		if st := checkStatus(t, devA); st.SplitTunnel != "off" || !st.SplitTunnelUnavailable {
			t.Fatalf("preset %q, unavailable %v:\n%s", st.SplitTunnel, st.SplitTunnelUnavailable, st.raw)
		}
		ping(t, devA, s4) // the overlay is never routed by the rules
		res, err = cli(t, devA, as(aliceUID, apiGID, "split-tunnel", "space"))
		if err != nil {
			t.Fatalf("back to the space's rules: %v\n%s%s", err, res.Stdout, res.Stderr)
		}
		if st := checkStatus(t, devA); st.SplitTunnel != "space" || !st.RulesEnforced {
			t.Fatalf("preset %q, enforced %v, want the space's", st.SplitTunnel, st.RulesEnforced)
		}
		res, err = cli(t, devA, as(aliceUID, apiGID, "split-tunnel", "sometimes"))
		if err == nil || !strings.Contains(res.Stderr, "no such split tunnel") {
			t.Fatalf("unknown preset: %v\n%s", err, res.Stderr)
		}
		res, err = cli(t, devA, as(malloryUID, "", "split-tunnel", "space"))
		if err == nil || !strings.Contains(res.Stderr, "permission denied") {
			t.Fatalf("mallory: %v\n%s", err, res.Stderr)
		}
	})

	t.Run("a device disconnects and leaves nothing up", func(t *testing.T) {
		res, err := cli(t, devA, as(aliceUID, apiGID, "disconnect"))
		if err != nil {
			t.Fatalf("disconnect: %v\n%s", err, res.Stdout)
		}
		checkStatus(t, devA, tunnelStopped)
		noPing(t, devA, "-c", "2", "-W", "1", s4.String())
		if err := wantTUNGone(devA, execTimeout); err != nil {
			t.Fatal(err)
		}
		ping(t, devB, s4) // the others carry on
		if _, err := cli(t, devA, as("", "", "connect")); err != nil {
			t.Fatal(err)
		}
		ping(t, devA, b4)
	})

	t.Run("a server reports its workers and listeners", func(t *testing.T) {
		res, err := cli(t, server, as("", "", "status"))
		if err != nil {
			t.Fatal(err)
		}
		// The gate is asked for its counts every few seconds.
		st := waitStatus(t, server, closedOff(true), tunnelServing, activeLink("udp"), func(st nodeStatus) error {
			if ls := st.PublicListeners; len(ls) == 0 || ls[0].Transport != "udp" || ls[0].Routed == "0" {
				return fmt.Errorf("public listeners %+v, want udp routing datagrams", ls)
			}
			return nil
		})
		if _, ok := st.counter("path.queue_full"); !ok {
			t.Errorf("no drop counters:\n%s", st.raw)
		}
		t.Logf("server-1:\n%s", res.Stdout)
		clean(t, "server-1's status", res.Stdout)
		res, err = cli(t, server, as("", "", "connect"))
		if err == nil || !strings.Contains(res.Stderr, "[closed_off]") {
			t.Fatalf("connect on a server: %v\n%s%s", err, res.Stdout, res.Stderr)
		}
	})

	t.Run("a device no entry node answers says so", func(t *testing.T) {
		if err := up["server-1"].Stop(); err != nil {
			t.Errorf("server-1: thinkpol up exited with %v:\n%s", err, up["server-1"].Output())
		}
		delete(up, "server-1")
		waitStatus(t, devA, tunnelRunning, reach(0, 1), problem("no_link_up"))
		t.Logf("device-a, nothing answering:\n%s", devA.MustExec(t, "thinkpol", "status"))
	})

	for name, p := range up {
		if err := p.Stop(); err != nil {
			t.Errorf("%s: thinkpol up exited with %v:\n%s", name, err, p.Output())
		}
	}
	for _, n := range []*lab.Node{server, devA} {
		// The lock file stays, unlocked, for the next run.
		if out := n.MustExec(t, "ls", "-A", "/run/thinkpol-api"); out != "api.lock\n" {
			t.Errorf("%s: left in /run/thinkpol-api: %s", n.Name, out)
		}
	}
}

// TestDisconnectLeavesNothingBehind is the teardown check behind the CLI
// (TestLocalAPI checks only the TUN): with the DNS map (rules and DNS),
// after `thinkpol disconnect` the TUN, the route table's rules and
// routes, the sites' ranges among them, the IPv6 guard table and the
// direct sites' are gone, and resolv.conf is the original: a site has its
// real address again, and the one that stood for it leads nowhere. All
// come back on `connect` — both families' rules, the tables with their
// chains, and AAAA resolution included. device-b carries on throughout.
func TestDisconnectLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, internetTopology)
	server, devA, devB, inet := l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB), l.Node(lab.Internet)
	inetIP := inet.IPv4(lab.NetServers)
	startResolvers(t, l)

	space, v1 := buildDNSMap(t, inet, server, devA, devB)
	s4, _ := space.overlay(1)
	a4, _ := space.overlay(2)
	b4, _ := space.overlay(3)

	original := osResolvConf(inetIP)
	devA.WriteFile(t, "/etc/resolv.conf", original)
	rulesBefore4, rulesBefore6, err := policyRules(devA, execTimeout)
	if err != nil {
		t.Fatal(err)
	}

	exit := startServerExit(t, server, inetIP, v1, netip.PrefixFrom(inetIP, 24).Masked())
	devBUp := startUp(t, devB)
	up := startUp(t, devA, "-connect=false")
	waitStatus(t, devA, closedOff(false))

	wantConnected := func(connected bool) error {
		rules4, rules6, err := policyRules(devA, pollTimeout)
		if err != nil {
			return err
		}
		if connected {
			if !routeTableRulesUp(rules4, rules6) {
				return fmt.Errorf("no route-table rules while connected:\n%s%s", rules4, rules6)
			}
		} else if rules4 != rulesBefore4 || rules6 != rulesBefore6 {
			return fmt.Errorf("rules after disconnecting:\n%s\n%s\nwant\n%s\n%s", rules4, rules6, rulesBefore4, rulesBefore6)
		}
		if !connected {
			if err := wantTUNGone(devA, pollTimeout); err != nil {
				return err
			}
		}
		routes4, routes6, err := routeTableRoutes(devA, pollTimeout)
		if err != nil {
			return err
		}
		if connected {
			// routetable.Table keeps unreachable routes in both families
			// whenever it is up (each overlay network's, IPv4's
			// 0.0.0.0/0 while the TUN is down, IPv6's ::/0): only the
			// TUN's own default in each family proves the routes came
			// back.
			if !strings.Contains(routes4, "default dev thinkpol0") || !strings.Contains(routes6, "default dev thinkpol0") {
				return fmt.Errorf("no TUN default in the route table's routes:\n%s\n%s", routes4, routes6)
			}
			if !strings.Contains(routes4, siteRanges[0].String()+" dev thinkpol0") || !strings.Contains(routes6, siteRanges[1].String()+" dev thinkpol0") {
				return fmt.Errorf("the sites' ranges aren't the TUN's:\n%s\n%s", routes4, routes6)
			}
		} else if routes4 != "" || routes6 != "" {
			return fmt.Errorf("the route table's routes after disconnecting:\n%s\n%s", routes4, routes6)
		}
		conf, err := execRead(devA, pollTimeout, "cat", "/etc/resolv.conf")
		if err != nil {
			return err
		}
		if connected {
			if !strings.Contains(conf, "nameserver "+a4.String()+"\n") {
				return fmt.Errorf("resolv.conf while connected:\n%s", conf)
			}
		} else if conf != string(original) {
			return fmt.Errorf("resolv.conf after disconnecting:\n%s\nwant\n%s", conf, original)
		}
		want := guardAbsent
		if connected {
			want = guardPresent
		}
		if err := wantTable(devA, pollTimeout, "thinkpol-sites", want); err != nil {
			return err
		}
		return wantGuard(devA, pollTimeout, want)
	}

	res, err := cli(t, devA, as("", "", "connect"))
	if err != nil {
		t.Fatalf("connect: %v\n%s", err, res.Stdout)
	}
	checkStatus(t, devA, tunnelRunning)
	ping(t, devA, s4)
	lab.Eventually(t, 30*time.Second, func() error { return wantConnected(true) })
	capture := devA.Capture(t, "")
	mustResolve(t, devA, "www.tunnel.test", false, foreignA)
	mustResolve(t, devA, "www.tunnel.test", true, foreignAAAA)
	mustResolve(t, devA, "device-b.lab.tpol.internal", false, b4.String())
	site := mustReachSite(t, devA, "www.direct.test", domesticA, devA.IPv4(lab.NetDevices))
	site6 := mustReachSite(t, devA, "www.direct.test", domesticAAAA, devA.IPv6(lab.NetDevices))
	if err := capture.Complete(); err != nil {
		t.Fatal(err)
	}
	noLeaks(t, capture.Stop(), inetIP)

	res, err = cli(t, devA, as("", "", "disconnect"))
	if err != nil {
		t.Fatalf("disconnect: %v\n%s", err, res.Stdout)
	}
	checkStatus(t, devA, tunnelStopped)
	lab.Eventually(t, 30*time.Second, func() error { return wantConnected(false) })
	noPing(t, devA, "-c", "2", "-W", "1", s4.String())
	mustResolve(t, devA, "www.direct.test", false, domesticA)
	mustResolve(t, devA, "www.direct.test", true, domesticAAAA)
	if out := devA.MustExec(t, "sh", "-c", "ip -4 route show table all; ip -6 route show table all"); strings.Contains(out, siteRanges[0].String()) || strings.Contains(out, siteRanges[1].String()) {
		t.Errorf("a route of the sites' ranges is left:\n%s", out)
	}
	for _, a := range []netip.Addr{site, site6} {
		if connected, out, err := curlFrom(devA, 3*time.Second, "-g", "http://"+netip.AddrPortFrom(a, wherePort).String()); connected || err != nil {
			t.Errorf("%v answers after disconnecting: %q, %v", a, out, err)
		}
	}
	ping(t, devB, s4) // the others carry on

	// And everything is back on connect.
	res, err = cli(t, devA, as("", "", "connect"))
	if err != nil {
		t.Fatalf("reconnect: %v\n%s", err, res.Stdout)
	}
	checkStatus(t, devA, tunnelRunning)
	ping(t, devA, s4)
	lab.Eventually(t, 30*time.Second, func() error { return wantConnected(true) })
	capture = devA.Capture(t, "")
	mustResolve(t, devA, "www.tunnel.test", false, foreignA)
	mustResolve(t, devA, "www.tunnel.test", true, foreignAAAA)
	mustReachSite(t, devA, "www4.direct.test", domesticA, devA.IPv4(lab.NetDevices))
	if err := capture.Complete(); err != nil {
		t.Fatal(err)
	}
	noLeaks(t, capture.Stop(), inetIP)

	if err := up.Stop(); err != nil {
		t.Errorf("device-a: thinkpol up exited with %v:\n%s", err, up.Output())
	}
	if err := devBUp.Stop(); err != nil {
		t.Errorf("device-b: thinkpol up exited with %v:\n%s", err, devBUp.Output())
	}
	if err := exit.Stop(); err != nil {
		t.Errorf("the exit: %v\n%s", err, exit.Output())
	}
}

// nodeKeySecrets are the keys of a node's node.key and space.pub, read
// with cat: each key field's value, which no status may show. A file
// missing one (a renamed field, a changed prefix) is an error, so a scan
// for them can't pass by finding nothing. Ids are left out: statuses show
// them.
func nodeKeySecrets(cat func(file string) string) ([]string, error) {
	var keys []string
	for _, file := range []keyfile.File{keyfile.NodeKey(), keyfile.SpacePublic()} {
		text := cat(file.Name)
		for _, f := range file.Fields() {
			if f == keyfile.NodeID() || f == keyfile.SpaceID() {
				continue
			}
			m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(f.Name+`: "`+f.Prefix) + `([0-9a-f]{64})"$`).FindStringSubmatch(text)
			if m == nil {
				return nil, fmt.Errorf("no %s in %s", f.Name, file.Name)
			}
			keys = append(keys, m[1])
		}
	}
	return keys, nil
}

// The local API test's scan reads the map and WireGuard private keys and
// the space's public keys, and refuses files it can't find them in.
func TestNodeKeySecretsReadsEveryKey(t *testing.T) {
	hexOf := func(b byte) string { return strings.Repeat(fmt.Sprintf("%02x", b), 32) }
	files := map[string]string{
		"node.key":  "# keys\nnode-id: \"tpnid:0102030405060708\"\nmap-private-key: \"tpmapsk:" + hexOf(1) + "\"\nwireguard-private-key: \"tpwgsk:" + hexOf(2) + "\"\n",
		"space.pub": "# keys\nspace-id: \"tpsid:" + hexOf(9)[:32] + "\"\nsigning-public-key: \"tpsignpk:" + hexOf(3) + "\"\nrecovery-public-key: \"tprecpk:" + hexOf(4) + "\"\n",
	}
	keys, err := nodeKeySecrets(func(f string) string { return files[f] })
	if err != nil || strings.Join(keys, " ") != strings.Join([]string{hexOf(1), hexOf(2), hexOf(3), hexOf(4)}, " ") {
		t.Fatalf("%v, %v", keys, err)
	}
	for _, broken := range []struct{ file, from, to string }{
		{"node.key", "map-private-key", "map-secret-key"},
		{"node.key", "tpwgsk:", ""},
		{"space.pub", "tprecpk:", "tpsignpk:"},
	} {
		bad := map[string]string{"node.key": files["node.key"], "space.pub": files["space.pub"]}
		bad[broken.file] = strings.Replace(bad[broken.file], broken.from, broken.to, 1)
		if keys, err := nodeKeySecrets(func(f string) string { return bad[f] }); err == nil {
			t.Errorf("%s with %s as %q: read %d keys", broken.file, broken.from, broken.to, len(keys))
		}
	}
}

// addrOn is a node's addresses on a network, if it is on it.
func addrOn(n *lab.Node, network string) (addrs []string, ok bool) {
	defer func() {
		if recover() != nil {
			addrs, ok = nil, false
		}
	}()
	a := n.Addr(network)
	return []string{a.IPv4.String(), a.IPv6.String()}, true
}
