//go:build lab

package lab_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	"github.com/KucherenkoIvan/thinkpol-vpn/telemetry"
)

// TestTheAppHearsOfACutBetweenServers runs lab/maps/telemetry.yaml with a key for the
// servers' telemetry. The link between the servers is cut: device-a, which asks server-1,
// has a record of it within 30 s of the server noticing. The link comes back while
// device-a is away, and once it is here again it gets both. Device-b asks too, and can
// open nothing.
func TestTheAppHearsOfACutBetweenServers(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, lab.Standard())
	server, far, dev, other := l.Node(lab.Server1), l.Node(lab.Server2), l.Node(lab.DeviceA), l.Node(lab.DeviceB)
	space := &m0Space{builder: l.Node(lab.Router), spec: "/src/lab/maps/telemetry.yaml", env: []string{
		"SERVER_1_IPV4=" + server.IPv4(lab.NetServers).String(), "SERVER_2_IPV4=" + far.IPv4(lab.NetServers).String(),
	}}
	space.builder.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys server-1 server-2 device-a device-b >/dev/null`)
	nodes := []*lab.Node{server, far, dev, other}
	maps := newJoinSpace(t, space, lab.Server1, lab.Server2, lab.DeviceA, lab.DeviceB)
	app := netmap.GenerateNodeKey()
	for i := range nodes[:2] {
		maps.recipients[i].Section.TelemetryKey = app.Public()
	}
	serverID, farID := maps.recipients[0].Section.Node.ID, maps.recipients[1].Section.Node.ID
	envelope, up := maps.build(t), map[*lab.Node]*lab.Process{}
	for _, n := range nodes {
		space.install(t, n, n.Name, envelope)
		if n == server {
			configure(t, n, egressTo(netip.PrefixFrom(far.IPv4(lab.NetServers), 24).Masked()))
		}
		up[n] = startUp(t, n)
	}
	for _, n := range nodes {
		waitStatus(t, n, mapApplied(maps.version()))
	}

	// says are the states of the servers' link in p's records, oldest first.
	says := func(p *lab.Process) (states []telemetry.State, last telemetry.Record) {
		t.Helper()
		for _, m := range recordLine.FindAllStringSubmatch(p.Output(), -1) {
			sealed, err := base64.StdEncoding.DecodeString(m[1])
			if err != nil {
				t.Fatal(err)
			}
			if last, err = telemetry.Open(app, serverID, sealed); err != nil {
				t.Fatal(err)
			}
			for _, l := range last.Links {
				if l.Neighbor == farID {
					states = append(states, l.State)
				}
			}
		}
		return states, last
	}
	await := func(p *lab.Process, within time.Duration, want ...telemetry.State) telemetry.Record {
		t.Helper()
		var last telemetry.Record
		lab.Eventually(t, within, func() error {
			var states []telemetry.State
			states, last = says(p)
			rest := want
			for _, s := range states {
				if len(rest) > 0 && s == rest[0] {
					rest = rest[1:]
				}
			}
			if len(rest) > 0 {
				return fmt.Errorf("the server's records say %v of the other; still to come: %v", states, rest)
			}
			return nil
		})
		return last
	}
	const way = 5 * time.Second // to the device, and until this test sees it

	watch, others := startRole(t, dev, "watch", serverID.String()), startRole(t, other, "watch", serverID.String())
	await(watch, 90*time.Second, telemetry.Up)
	await(others, 90*time.Second, telemetry.Up) // the test has the app's key; device-b has its own
	otherKey := netmap.NodePrivateKey(space.keyField(t, "device-b.key", keyfile.MapPrivateKey()))
	for _, m := range recordLine.FindAllStringSubmatch(others.Output(), -1) {
		sealed, err := base64.StdEncoding.DecodeString(m[1])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := telemetry.Open(otherKey, serverID, sealed); !errors.Is(err, telemetry.ErrRecord) {
			t.Errorf("another member opens a record: %v", err)
		}
	}

	cut(t, server, far)
	waitStatusFor(t, server, 60*time.Second, nil, linkWith(farID.String(), false))
	noticed := time.Now()
	r := await(watch, 30*time.Second+way, telemetry.Up, telemetry.Down)
	t.Logf("the device knew %v after the server did", time.Since(noticed).Round(100*time.Millisecond))
	for _, l := range r.Links {
		if l.Neighbor == farID && (r.At.Sub(l.Since) > 31*time.Second || l.LastFailure == "") {
			t.Errorf("recorded %v after it went down: %+v", r.At.Sub(l.Since), l)
		}
	}

	_ = watch.Stop()
	_ = up[dev].Stop()
	server.MustExec(t, "nft", "delete", "table", "inet", "cut")
	waitStatusFor(t, server, 60*time.Second, nil, linkWith(farID.String(), true))
	time.Sleep(31 * time.Second) //nolint:forbidigo // the server must have recorded it before device-a is back, and tells nobody that this test could ask
	startUp(t, dev)
	waitStatus(t, dev, linkUp)
	await(startRole(t, dev, "watch", serverID.String()), 60*time.Second, telemetry.Down, telemetry.Up)
}

var recordLine = regexp.MustCompile(`(?m)^record (\S+)$`)

// linkWith: the node's link with a neighbor is up, or isn't.
func linkWith(neighbor string, up bool) statusCheck {
	return func(st nodeStatus) error {
		if st.DataPlane != nil {
			for _, n := range st.DataPlane.Neighbors {
				if n.NodeID == neighbor && (n.State == "up") == up {
					return nil
				}
			}
		}
		return fmt.Errorf("the link with %s isn't as it should be; up: %v", neighbor, up)
	}
}

// cut has n and other hear nothing of each other between the servers, until the table goes.
func cut(t *testing.T, n, other *lab.Node) {
	t.Helper()
	n.WriteFile(t, "/tmp/cut.nft", fmt.Appendf(nil, `table inet cut {
	chain in { type filter hook prerouting priority -300; ip saddr %[1]s drop; }
	chain out { type filter hook output priority -300; ip daddr %[1]s drop; }
}`, other.IPv4(lab.NetServers)))
	n.MustExec(t, "nft", "-f", "/tmp/cut.nft")
}
