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

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// churnLinks is how many veth pairs the churn adds and deletes, one at a
// time; churnPrefix names them.
const (
	churnLinks  = 20
	churnPrefix = "tpchurn"
)

// TestUnrelatedChurnLeavesTheRouteTableAlone is TP-301's: device-a
// enforces its route table (routes "all", the default rules) while veth
// pairs of no one's come and go, with public addresses (never trusted
// on-link, so the layout gets no rule for them) and a static route each,
// as a host's containers do. The churn reaches the watcher: the change
// re-applies and the link and route events grow. Yet the route table
// removes no route and no rule but each churned link's own rule 5298
// (oif), holds what it held once the churn is over, and pings through the
// tunnel lose nothing meanwhile.
func TestUnrelatedChurnLeavesTheRouteTableAlone(t *testing.T) {
	t.Parallel()
	l := tunnelPool.Acquire(t)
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

	srv := startUp(t, server, "-map-poll", "1s")
	startUp(t, dev, "-map-poll", "1s")
	waitLog(t, srv, workerApplied(v1))
	waitStatus(t, dev, mapApplied(v1), routeTableEnforced)
	s4, s6 := space.overlay(1)
	ping(t, dev, s4)
	ping(t, dev, s6)

	// held is everything of the route table's: its routes (protocol 86)
	// and the policy rules, both families.
	held := func(timeout time.Duration) (string, error) {
		r4, r6, err := routeTableRoutes(dev, timeout)
		if err != nil {
			return "", err
		}
		p4, p6, err := policyRules(dev, timeout)
		if err != nil {
			return "", err
		}
		return strings.Join([]string{r4, r6, p4, p6}, "\n--\n"), nil
	}
	before, err := held(execTimeout)
	if err != nil {
		t.Fatal(err)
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

	// The kernel's own account of every route and rule deleted while the
	// churn runs, labelled [ROUTE] or [RULE].
	monitor := dev.Start(t, "ip", "-o", "monitor", "label", "route", "rule")
	// Pings through the tunnel for longer than the churn takes.
	pings := []*lab.Process{
		dev.Start(t, "ping", "-q", "-n", "-i", "0.2", "-c", "100", "-W", "2", s4.String()),
		dev.Start(t, "ping", "-6", "-q", "-n", "-i", "0.2", "-c", "100", "-W", "2", s6.String()),
	}
	time.Sleep(time.Second) // the monitor listening, the pings under way

	var script strings.Builder
	script.WriteString("set -e\n")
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
	dev.MustExec(t, "sh", "-c", script.String())

	// Once the churn is over, the route table holds what it held: the
	// churned links' rules came and went with them.
	lab.Eventually(t, 30*time.Second, func() error {
		after, err := held(pollTimeout)
		if err != nil {
			return err
		}
		if after != before {
			return fmt.Errorf("the route table after the churn:\n%s\nwant\n%s", after, before)
		}
		return nil
	})
	lab.Eventually(t, 30*time.Second, func() error {
		c, err := deviceCounters(dev, pollTimeout)
		if err != nil {
			return err
		}
		// Each link brings an event when it comes and one when it goes,
		// and so a re-apply each, give or take bursts coalesced.
		for name, least := range map[string]uint64{
			"route_table.reapplies.change": churnLinks,
			"route_table.events.links":     2 * churnLinks,
			"route_table.events.routes":    churnLinks,
		} {
			if got := c[name] - was[name]; got < least {
				return fmt.Errorf("%s grew by %d over the churn, want %d or more: it didn't reach the watcher", name, got, least)
			}
		}
		return nil
	})

	grown := counters()
	var split []string
	for _, name := range []string{
		"reapplies", "reapplies.change", "reapplies.backstop", "reapplies.retry", "reapplies.resume", "reapplies.guard",
		"events.links", "events.addresses", "events.routes", "events.rules", "events.lost",
	} {
		split = append(split, fmt.Sprintf("%s +%d", name, grown["route_table."+name]-was["route_table."+name]))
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
	out := monitor.Output()
	if !strings.Contains(out, "Deleted") || !strings.Contains(out, churnPrefix+strconv.Itoa(churnLinks-1)) {
		t.Fatalf("ip monitor didn't see the churn: it proves nothing:\n%s", out)
	}
	rulesGone := 0
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "[RULE]Deleted"):
			rulesGone++
			if !strings.Contains(line, "oif "+churnPrefix) {
				t.Errorf("a rule deleted during the churn that isn't a churned link's: %s", line)
			}
		case strings.HasPrefix(line, "[ROUTE]Deleted"):
			if strings.Contains(line, "proto 86") || strings.Contains(line, "table 29808") {
				t.Errorf("a route of the route table deleted during the churn: %s", line)
			}
		}
	}
	t.Logf("the churned links' own rules deleted: %d", rulesGone)
}
