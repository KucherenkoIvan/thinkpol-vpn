package localapi

import (
	"fmt"
	"strings"
	"testing"

	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// The rule preset line says whether the data plane enforces the preset:
// not yet while disconnected, nor while laying it out is retried; and
// whether the rest of its layout is retried.
func TestTheRulePresetLineSaysWhetherItIsEnforced(t *testing.T) {
	for _, tc := range []struct {
		name string
		st   *localapiv1.Status
		want string
	}{
		{"enforced", &localapiv1.Status{RulePreset: "everything", RulesEnforced: true, DataPlane: &localapiv1.DataPlane{}}, "rule preset:\teverything\n"},
		{"disconnected", &localapiv1.Status{RulePreset: "everything"}, "rule preset:\teverything (applies once connected)\n"},
		{"layout retried", &localapiv1.Status{RulePreset: "everything", DataPlane: &localapiv1.DataPlane{}},
			"rule preset:\teverything (not enforced yet: laying it out failed, retrying)\n"},
		{"in place, the rest retried", &localapiv1.Status{RulePreset: "everything", RulesEnforced: true, DataPlane: &localapiv1.DataPlane{},
			Health: &localapiv1.Health{Problems: []string{"rule_preset_incomplete"}}},
			"rule preset:\teverything (in place; laying out the rest of it failed, retrying)\n"},
		{"unavailable", &localapiv1.Status{RulePreset: "everything", RulesEnforced: true, RulePresetUnavailable: true, DataPlane: &localapiv1.DataPlane{}},
			"rule preset:\teverything (unavailable in this space: failing closed)\n"},
		{"overlay only", &localapiv1.Status{RulePreset: "everything", RulePresetUnavailable: true, DataPlane: &localapiv1.DataPlane{}, RouteScope: localapiv1.RouteScope_ROUTE_SCOPE_OVERLAY},
			"rule preset:\teverything (doesn't apply: this device routes the overlay alone)\n" +
				"routes:\toverlay only (the other nodes' addresses; everything else follows the system's routing and resolves direct; no kill switch or IPv6 guard)\n"},
		{"all routes", &localapiv1.Status{RulePreset: "space", RulesEnforced: true, DataPlane: &localapiv1.DataPlane{}, RouteScope: localapiv1.RouteScope_ROUTE_SCOPE_ALL}, "rule preset:\tspace\n"},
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
