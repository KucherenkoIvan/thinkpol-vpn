//go:build lab

package lab_test

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// churnLinks is how many veth pairs the churn adds and deletes, one at a
// time, each for churnStep; churnPrefix names them.
const (
	churnLinks  = 20
	churnPrefix = "tpchurn"
	churnStep   = 500 * time.Millisecond
	// routeTableDebounce is the route table's coalescing window
	// (routetable's debounce): a loop re-applies at least once per window.
	routeTableDebounce = 200 * time.Millisecond
	// churnTUN is device-a's TUN: on Linux the overlay owner writes only
	// its addresses, so the overlay's routes are the kernel's prefix
	// routes on it.
	churnTUN = "thinkpol0"
)

// ourRoute matches a route of thinkpol's as ip prints it: on the TUN (the
// overlay's), with an owner's protocol (83 + the owner, netcfg's Linux
// RouteProtocol), or in the route table's own table.
var ourRoute = func() *regexp.Regexp {
	alt := []string{fmt.Sprintf(`table %d\b`, routetable.Table), `dev ` + churnTUN + `\b`}
	for _, o := range netcfg.Owners {
		alt = append(alt, fmt.Sprintf(`proto %d\b`, 83+int(o)))
	}
	return regexp.MustCompile(strings.Join(alt, "|"))
}()

// TestUnrelatedChurnLeavesThinkpolsRoutesAlone: device-a enforces its
// route table (routes "all", the default rules) while veth pairs of no
// one's come and go, with public addresses (never trusted on-link, so the
// layout gets no rule for them) and a static route each, as a host's
// containers do. The churn reaches the watcher: the change re-applies and
// the link and route events grow. Yet no route of thinkpol's (the
// overlay's on the TUN, any owner's protocol, the route table's table) is
// written meanwhile, no rule but each
// churned link's own rule 5298 (oif) comes or goes, everything holds what
// it held once the churn is over, the re-applies stop with the churn (no
// loop), and pings through the tunnel lose nothing.
func TestUnrelatedChurnLeavesThinkpolsRoutesAlone(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, tunnelTopology.WithCleanLinks("no ping may be lost during the churn"))
	server, dev, router := l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.Router)
	space := newM0Space(t, router, server)
	envelope, v1 := space.build(t)
	space.install(t, server, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
		defer cancel()
		for i := range churnLinks {
			_, _ = dev.Exec(ctx, "ip", "link", "del", churnPrefix+strconv.Itoa(i)) // its peer goes with it
		}
	})

	srv := startUp(t, server)
	startUp(t, dev)
	waitLog(t, srv, workerApplied(v1))
	waitStatus(t, dev, mapApplied(v1), routeTableEnforced)
	s4, s6 := space.overlay(1)
	ping(t, dev, s4)
	ping(t, dev, s6)

	// held is every route on the TUN, the route table's routes and the
	// policy rules, both families.
	held := func(timeout time.Duration) (string, error) {
		var parts []string
		for _, args := range [][]string{
			{"ip", "-4", "route", "show", "table", "all", "dev", churnTUN},
			{"ip", "-6", "route", "show", "table", "all", "dev", churnTUN},
		} {
			out, err := execRead(dev, timeout, args...)
			if err != nil {
				return "", err
			}
			parts = append(parts, out)
		}
		r4, r6, err := routeTableRoutes(dev, timeout)
		if err != nil {
			return "", err
		}
		p4, p6, err := policyRules(dev, timeout)
		if err != nil {
			return "", err
		}
		return strings.Join(append(parts, r4, r6, p4, p6), "\n--\n"), nil
	}
	before, err := held(execTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(before, "proto kernel") {
		t.Fatalf("no overlay route on %s to watch:\n%s", churnTUN, before)
	}
	counters := func() map[string]uint64 {
		t.Helper()
		c, err := deviceCounters(dev, execTimeout)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	was := counters()

	// The kernel's own account of every route and rule written while the
	// churn runs, labelled [ROUTE] or [RULE], between two markers of the
	// test's own.
	const markerFrom = "from 192.0.2.250 "
	monitor := dev.Start(t, "ip", "-o", "monitor", "label", "route", "rule")
	// marker adds and deletes a rule of its own until the monitor shows
	// both, and returns how much the monitor has said by then. It repeats
	// them because the monitor may subscribe after the first add.
	marker := func(pref string) int {
		var out string
		lab.Eventually(t, 10*time.Second, func() error {
			dev.MustExec(t, "ip", "rule", "add", "pref", pref, "from", "192.0.2.250", "lookup", "main")
			dev.MustExec(t, "ip", "rule", "del", "pref", pref)
			out = monitor.Output()
			if strings.Count(out, pref+":\t"+markerFrom) < 2 && strings.Count(out, pref+": "+markerFrom) < 2 {
				return fmt.Errorf("the monitor hasn't shown marker %s yet:\n%s", pref, out)
			}
			return nil
		})
		return len(out)
	}
	from := marker("31998")

	// Pings through the tunnel, started with the churn and lasting a few
	// seconds past its end.
	count := strconv.Itoa(int((churnLinks*churnStep + 5*time.Second) / (200 * time.Millisecond)))
	pings := []*lab.Process{
		dev.Start(t, "ping", "-q", "-n", "-i", "0.2", "-c", count, "-W", "2", s4.String()),
		dev.Start(t, "ping", "-6", "-q", "-n", "-i", "0.2", "-c", count, "-W", "2", s6.String()),
	}

	var script strings.Builder
	script.WriteString("set -e\n")
	// Paced past the debounce, so that each change is applied on its own.
	for i := range churnLinks {
		name := churnPrefix + strconv.Itoa(i)
		fmt.Fprintf(&script, "ip link add %s type veth peer name %sp\n", name, name)
		fmt.Fprintf(&script, "ip link set %s up\nip link set %sp up\n", name, name)
		fmt.Fprintf(&script, "ip addr add 192.0.2.%d/29 dev %s\n", i*8+1, name)
		fmt.Fprintf(&script, "ip -6 addr add 2001:db8:c0:%x::1/64 dev %s nodad\n", i, name)
		fmt.Fprintf(&script, "ip route add 198.51.100.%d/29 via 192.0.2.%d dev %s\n", i*8, i*8+2, name)
		script.WriteString("sleep 0.3\n")
		fmt.Fprintf(&script, "ip link del %s\n", name)
		script.WriteString("sleep 0.2\n")
	}
	churnStart := time.Now()
	dev.MustExec(t, "sh", "-c", script.String())
	t.Logf("the churn took %s", time.Since(churnStart).Round(time.Millisecond))
	for _, p := range pings {
		select {
		case <-p.Done():
			t.Errorf("a ping ended before the churn did: it didn't cover it:\n%s", p.Output())
		default:
		}
	}

	// Once the churn is over, everything holds what it held: the churned
	// links' rules came and went with them.
	lab.Eventually(t, 30*time.Second, func() error {
		after, err := held(pollTimeout)
		if err != nil {
			return err
		}
		if after != before {
			return fmt.Errorf("thinkpol's routes and the rules after the churn:\n%s\nwant\n%s", after, before)
		}
		return nil
	})
	to := marker("31999")

	// The churn reached the watcher: each link brings events when it comes
	// and when it goes, and so re-applies, give or take bursts coalesced.
	// Then the re-applies stop: a loop through our own writes would keep
	// re-applying every debounce window.
	change := localapi.ReappliesPrefix + "change"
	var settled map[string]uint64
	lab.Eventually(t, 30*time.Second, func() error {
		c, err := deviceCounters(dev, pollTimeout)
		if err != nil {
			return err
		}
		for name, least := range map[string]uint64{
			change:                           churnLinks / 2,
			localapi.EventsPrefix + "links":  2 * churnLinks,
			localapi.EventsPrefix + "routes": churnLinks,
		} {
			if got := c[name] - was[name]; got < least {
				return fmt.Errorf("%s grew by %d over the churn, want %d or more: it didn't reach the watcher", name, got, least)
			}
		}
		if settled == nil || c[change] != settled[change] {
			settled = c
			return fmt.Errorf("%s still growing: %d", change, c[change]-was[change])
		}
		return nil
	})
	// Nothing may happen now, so there is only the time to wait for.
	time.Sleep(10 * routeTableDebounce)
	if quiet := counters(); quiet[change] != settled[change] {
		t.Errorf("%s grew by %d in %s after the churn: the route table keeps re-applying", change, quiet[change]-settled[change], 10*routeTableDebounce)
	}

	grown := counters()
	if own := localapi.EventsPrefix + "own_routes"; grown[own] != was[own] {
		t.Errorf("%s grew by %d over the churn: a route of the route table's went", own, grown[own]-was[own])
	}
	split := []string{fmt.Sprintf("reapplies +%d", grown["route_table.reapplies"]-was["route_table.reapplies"])}
	for _, name := range localapi.RouteTableTriggers() {
		split = append(split, fmt.Sprintf("reapplies.%s +%d", name, grown[localapi.ReappliesPrefix+name]-was[localapi.ReappliesPrefix+name]))
	}
	for _, name := range localapi.RouteTableEvents() {
		split = append(split, fmt.Sprintf("events.%s +%d", name, grown[localapi.EventsPrefix+name]-was[localapi.EventsPrefix+name]))
	}
	t.Logf("over %d links' churn: %s", churnLinks, strings.Join(split, ", "))

	transmitted := regexp.MustCompile(`(\d+) packets transmitted, (\d+) received`)
	for _, p := range pings {
		select {
		case <-p.Done():
		case <-time.After(time.Minute):
			t.Fatalf("a ping still running a minute after the churn:\n%s", p.Output())
		}
		m := transmitted.FindStringSubmatch(p.Output())
		if m == nil {
			t.Fatalf("ping: %v\n%s", p.Err(), p.Output())
		}
		if m[1] != m[2] || m[1] == "0" {
			t.Errorf("ping through the tunnel lost packets during the churn: %s transmitted, %s received:\n%s", m[1], m[2], p.Output())
		}
	}

	_ = monitor.Stop() // ended by a signal: its exit status says nothing
	var seen []string
	for _, line := range strings.Split(monitor.Output()[from:to], "\n") {
		if line != "" && !strings.Contains(line, markerFrom) {
			seen = append(seen, line)
		}
	}
	churn := strings.Join(seen, "\n")
	if !strings.Contains(churn, churnPrefix+"0 ") || !strings.Contains(churn, churnPrefix+strconv.Itoa(churnLinks-1)+" ") {
		t.Fatalf("ip monitor didn't see the whole churn (the first and the last link): it proves nothing:\n%s", churn)
	}
	rules := map[bool]int{} // by deleted
	for _, line := range seen {
		switch {
		case strings.HasPrefix(line, "[RULE]"):
			if !strings.Contains(line, "oif "+churnPrefix) {
				t.Errorf("a rule written during the churn that isn't a churned link's: %s", line)
			}
			rules[strings.HasPrefix(line, "[RULE]Deleted")]++
		case strings.HasPrefix(line, "[ROUTE]") && ourRoute.MatchString(line):
			t.Errorf("a route of thinkpol's written during the churn: %s", line)
		}
	}
	t.Logf("the churned links' own rules: %d added, %d deleted", rules[false], rules[true])
}
