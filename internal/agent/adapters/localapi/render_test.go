package localapi

import (
	"fmt"
	"strings"
	"testing"
	"time"

	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// The split tunnel line says whether the data plane enforces the preset:
// not yet while stopped, nor while laying it out is retried; and
// whether the rest of its layout is retried.
func TestTheSplitTunnelLineSaysWhetherItIsEnforced(t *testing.T) {
	for _, tc := range []struct {
		name string
		st   *localapiv1.Status
		want string
	}{
		{"enforced", &localapiv1.Status{SplitTunnel: "off", RulesEnforced: true, DataPlane: &localapiv1.DataPlane{}}, "split tunnel:\toff\n"},
		{"stopped", &localapiv1.Status{SplitTunnel: "off"}, "split tunnel:\toff (applies once connected)\n"},
		{"layout retried", &localapiv1.Status{SplitTunnel: "off", DataPlane: &localapiv1.DataPlane{}},
			"split tunnel:\toff (not enforced yet: laying it out failed, retrying)\n"},
		{"in place, the rest retried", &localapiv1.Status{SplitTunnel: "off", RulesEnforced: true, DataPlane: &localapiv1.DataPlane{},
			Health: &localapiv1.Health{Problems: []string{"split_tunnel_incomplete"}}},
			"split tunnel:\toff (in place; laying out the rest of it failed, retrying)\n"},
		{"unavailable", &localapiv1.Status{SplitTunnel: "off", RulesEnforced: true, SplitTunnelUnavailable: true, DataPlane: &localapiv1.DataPlane{}},
			"split tunnel:\toff (unavailable in this space: failing closed)\n"},
		{"mode lan", &localapiv1.Status{SplitTunnel: "off", SplitTunnelUnavailable: true, DataPlane: &localapiv1.DataPlane{}, Mode: localapiv1.Mode_MODE_LAN},
			"split tunnel:\toff (doesn't apply in mode lan)\n" +
				"mode:\tlan (only the other nodes' addresses go through the space; everything else follows the system's routing and resolves direct; the kill switch isn't applied and there is no IPv6 guard)\n"},
		{"mode tunnel", &localapiv1.Status{SplitTunnel: "space", RulesEnforced: true, DataPlane: &localapiv1.DataPlane{}, Mode: localapiv1.Mode_MODE_TUNNEL}, "split tunnel:\tspace\n"},
	} {
		var b strings.Builder
		line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
		tc.st.Isolation = "container" // the preset line alone
		writeDeviceSettings(line, tc.st)
		if b.String() != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, b.String(), tc.want)
		}
	}
}

func TestTheStatusOfAMachineInNoSpaceShowsNoSpaceOfZeros(t *testing.T) {
	for _, problem := range []string{"no_space", "joining"} {
		var b strings.Builder
		st := &localapiv1.Status{SpaceId: "00000000", Health: &localapiv1.Health{Problems: []string{problem}}}
		if err := WriteStatus(&b, st, time.Now()); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(b.String(), "map version") || strings.Contains(b.String(), st.SpaceId) {
			t.Errorf("%s:\n%s", problem, b.String())
		}
	}
}

// Whoever was removed reads what to do, and why nothing leaves the machine if that is so.
func TestTheStatusOfARemovedMachineSaysWhatToDo(t *testing.T) {
	for _, held := range []bool{false, true} {
		var b strings.Builder
		st := &localapiv1.Status{Health: &localapiv1.Health{Problems: []string{"removed_from_space"}}, KillSwitch: &localapiv1.KillSwitch{On: held, Active: held, Enforced: true}}
		if err := WriteStatus(&b, st, time.Now()); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), "`thinkpol leave`") || strings.Contains(b.String(), "`thinkpol kill-switch off`") != held {
			t.Errorf("kill switch %v:\n%s", held, b.String())
		}
	}
}

func TestPluginsAreListedWithTheLinksThatUseThem(t *testing.T) {
	links := func(up ...bool) (ls []*localapiv1.Link) {
		for _, u := range up {
			ls = append(ls, &localapiv1.Link{Transport: "pigeon", Up: u}, &localapiv1.Link{Transport: "udp", Up: true})
		}
		return ls
	}
	st := &localapiv1.Status{
		Plugins: []*localapiv1.TransportPlugin{{Transport: "gone", Version: "1", State: "running"}, {Transport: "owl", State: "exited"}, {Transport: "pigeon", Version: "7", State: "running"}},
		DataPlane: &localapiv1.DataPlane{
			Peers:     []*localapiv1.Peer{{NodeId: "1", Name: "server"}},
			Neighbors: []*localapiv1.Neighbor{{NodeId: "1", Links: links(true)}, {NodeId: "2", Links: links(true)}, {NodeId: "3", Links: links(false)}},
		},
	}
	if nodes, known := LinksOver(st, "pigeon"); !known || strings.Join(nodes, " ") != "server 2" {
		t.Errorf("links over pigeon: %v, %v", nodes, known)
	}
	if _, known := LinksOver(&localapiv1.Status{}, "pigeon"); known {
		t.Error("the links of a worker that isn't ready are known")
	}
	row := func(installed map[string]string, st *localapiv1.Status, name string) []string {
		t.Helper()
		var b strings.Builder
		if err := WritePlugins(&b, installed, st); err != nil {
			t.Fatal(err)
		}
		for l := range strings.Lines(b.String()) {
			if f := strings.Fields(l); f[0] == name {
				return f
			}
		}
		t.Fatalf("no %s in\n%s", name, b.String())
		return nil
	}
	installed := map[string]string{"owl": "/owl", "pigeon": "/pigeon", "raven": "/raven"}
	if got := strings.Join(row(installed, st, "pigeon"), " "); got != "pigeon 7 running 2" {
		t.Error(got)
	}
	if got := row(installed, st, "owl"); !strings.Contains(strings.Join(got, " "), "exited") {
		t.Error(got)
	}
	for _, name := range []string{"gone", "raven"} { // not yet as the config says
		if got := row(installed, st, name); !strings.Contains(strings.Join(got, " "), "restarts") {
			t.Error(got)
		}
	}
	if got := strings.Join(row(nil, st, "gone"), " "); got != "gone 1 running 0" {
		t.Errorf("a user who can't read the config: %s", got)
	}
	if got := row(installed, nil, "pigeon"); got[len(got)-1] != "unknown" {
		t.Error(got)
	}
}
