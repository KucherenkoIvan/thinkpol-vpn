//go:build lab

package lab_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	"github.com/KucherenkoIvan/thinkpol-vpn/telemetry"
)

// TestTheAppHearsOfACutBetweenServers runs lab/maps/failover.yaml with a key for the
// servers' telemetry. The link between an entry and the relay is cut: the device that asks
// the entry has a record of it within 30 s of the entry noticing. The link comes back
// while the device is away, and once it is here again it gets both.
func TestTheAppHearsOfACutBetweenServers(t *testing.T) {
	t.Parallel()
	c := startTwoEntries(t, "failover.yaml")
	c.startDevice(t)
	maps := newJoinSpace(t, c.space, "server-ru1", "server-ru2", serverMid, serverNL, lab.DeviceA)
	app, entry := netmap.GenerateNodeKey(), c.servers[0]
	for i := range c.servers {
		maps.recipients[i].Section.TelemetryKey = app.Public()
	}
	entryID, midID := maps.recipients[0].Section.Node.ID, maps.recipients[2].Section.Node.ID
	c.dev.WriteFile(t, "/tmp/telemetry.bin", maps.build(t))
	if err := startRole(t, c.dev, "hand-in", "/tmp/telemetry.bin").Err(); err != nil {
		t.Fatal(err)
	}
	c.version = maps.version()
	waitStatus(t, entry, mapApplied(c.version))

	// says are the states of the link to the relay in p's records, oldest first.
	says := func(p *lab.Process) (states []telemetry.State, last telemetry.Record) {
		t.Helper()
		for _, m := range regexp.MustCompile(`(?m)^record (\S+)$`).FindAllStringSubmatch(p.Output(), -1) {
			sealed, err := base64.StdEncoding.DecodeString(m[1])
			if err != nil {
				t.Fatal(err)
			}
			if _, err := telemetry.Open(netmap.GenerateNodeKey(), entryID, sealed); !errors.Is(err, telemetry.ErrRecord) {
				t.Errorf("a record opens with another key: %v", err)
			}
			if last, err = telemetry.Open(app, entryID, sealed); err != nil {
				t.Fatal(err)
			}
			for _, l := range last.Links {
				if l.Neighbor == midID {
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
				return fmt.Errorf("the entry's records say %v of the relay; still to come: %v", states, rest)
			}
			return nil
		})
		return last
	}
	relay := func(up bool) statusCheck {
		return func(st nodeStatus) error {
			if st.DataPlane != nil {
				for _, n := range st.DataPlane.Neighbors {
					if n.NodeID == midID.String() && n.Up == up {
						return nil
					}
				}
			}
			return fmt.Errorf("the relay isn't up: %v", up)
		}
	}
	const way = 5 * time.Second // to the device, and until this test sees it

	watch := startRole(t, c.dev, "watch", entryID.String())
	await(watch, 90*time.Second, telemetry.Up)
	mend := c.cutOff(t)
	waitStatusFor(t, entry, 60*time.Second, nil, relay(false))
	noticed := time.Now()
	r := await(watch, 30*time.Second+way, telemetry.Up, telemetry.Down)
	t.Logf("the device knew %v after the entry did", time.Since(noticed).Round(100*time.Millisecond))
	for _, l := range r.Links {
		if l.Neighbor == midID && (r.At.Sub(l.Since) > 31*time.Second || l.LastFailure == "") {
			t.Errorf("recorded %v after it went down: %+v", r.At.Sub(l.Since), l)
		}
	}

	_ = watch.Stop()
	_ = c.up[c.dev].Stop()
	mend()
	waitStatusFor(t, entry, 60*time.Second, nil, relay(true))
	time.Sleep(31 * time.Second) //nolint:forbidigo // the device is to be away until the entry has recorded it, and nobody else is told
	c.startDevice(t)
	await(startRole(t, c.dev, "watch", entryID.String()), 60*time.Second, telemetry.Down, telemetry.Up)
}
