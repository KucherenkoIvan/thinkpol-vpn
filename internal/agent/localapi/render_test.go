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
		{"stopped", &localapiv1.Status{SplitTunnel: "off"}, "split tunnel:\toff (applies once the tunnel runs)\n"},
		{"layout retried", &localapiv1.Status{SplitTunnel: "off", DataPlane: &localapiv1.DataPlane{}},
			"split tunnel:\toff (not enforced yet: laying it out failed, retrying)\n"},
		{"in place, the rest retried", &localapiv1.Status{SplitTunnel: "off", RulesEnforced: true, DataPlane: &localapiv1.DataPlane{},
			Health: &localapiv1.Health{Problems: []string{"split_tunnel_incomplete"}}},
			"split tunnel:\toff (in place; laying out the rest of it failed, retrying)\n"},
		{"unavailable", &localapiv1.Status{SplitTunnel: "off", RulesEnforced: true, SplitTunnelUnavailable: true, DataPlane: &localapiv1.DataPlane{}},
			"split tunnel:\toff (unavailable in this space: failing closed)\n"},
		{"overlay only", &localapiv1.Status{SplitTunnel: "off", SplitTunnelUnavailable: true, DataPlane: &localapiv1.DataPlane{}, RouteScope: localapiv1.RouteScope_ROUTE_SCOPE_OVERLAY},
			"split tunnel:\toff (doesn't apply: this device routes the overlay alone)\n" +
				"routes:\toverlay only (the other nodes' addresses; everything else follows the system's routing and resolves direct; no kill switch or IPv6 guard)\n"},
		{"all routes", &localapiv1.Status{SplitTunnel: "space", RulesEnforced: true, DataPlane: &localapiv1.DataPlane{}, RouteScope: localapiv1.RouteScope_ROUTE_SCOPE_ALL}, "split tunnel:\tspace\n"},
	} {
		var b strings.Builder
		line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
		tc.st.Mode = localapiv1.Mode_MODE_SERVER // the preset line alone
		writeDeviceSettings(line, tc.st)
		if b.String() != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, b.String(), tc.want)
		}
	}
}

// Without a space the status says so and names the command, and shows no space of
// zeros.
func TestTheStatusOfAMachineInNoSpaceSaysWhatToDo(t *testing.T) {
	for problem, want := range map[string]string{"no_space": "thinkpol join <link>", "joining": "joining one"} {
		var b strings.Builder
		st := &localapiv1.Status{Mode: localapiv1.Mode_MODE_DEVICE, SpaceId: "00000000", Health: &localapiv1.Health{Problems: []string{problem}}}
		if err := WriteStatus(&b, st, time.Now()); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), want) || strings.Contains(b.String(), "map version") || strings.Contains(b.String(), st.SpaceId) {
			t.Errorf("%s:\n%s", problem, b.String())
		}
	}
}
