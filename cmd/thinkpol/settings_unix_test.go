//go:build unix

package main

import (
	"regexp"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/agenttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// A setting is `<setting> [value]` (docs/design/api-overview.md,
// "Verdicts"): with no value the command prints the setting alone, and whose word it is if the agent says, with
// one it sets it and prints the status that shows it.
func TestASettingIsShownWithNoValueAndSetWithOne(t *testing.T) {
	st := connectedDevice()
	st.KillSwitch.Enforced = true
	st.Sources = map[string]domain.Source{"connect_on_boot": domain.FromSpace}
	socket := serveStatus(t, agenttest.New(t, st))
	for _, c := range []struct {
		setting    string
		shown      map[string]string // by value: what the bare command prints
		statusLine string            // the status line's head, which the value follows
	}{
		{"kill-switch", map[string]string{"off": "kill-switch: off, local network off\n", "on": "kill-switch: on, local network off (in place)\n"}, `kill switch: +`},
		{"connect-on-boot", map[string]string{"off": "connect-on-boot: off; from the space\n", "on": "connect-on-boot: on; from the space\n"}, `connect-on-boot: +`},
	} {
		for _, value := range []string{"off", "on", "off"} {
			if code, stdout, stderr := runCLI(t, c.setting, "-socket", socket, value); code != exitOK || !regexp.MustCompile(`(?m)^`+c.statusLine+value+`\b`).MatchString(stdout) {
				t.Errorf("%s %s: exit %d\n%s%s", c.setting, value, code, stdout, stderr)
			}
			if code, stdout, stderr := runCLI(t, c.setting, "-socket", socket); code != exitOK || stdout != c.shown[value] {
				t.Errorf("%s after %s: exit %d, printed %q, want %q\n%s", c.setting, value, code, stdout, c.shown[value], stderr)
			}
		}
	}
}

func TestTheModeIsShownAndSet(t *testing.T) {
	node := agenttest.New(t, connectedDevice())
	socket := serveStatus(t, node)
	for arg, mode := range map[string]domain.Mode{"tunnel": domain.ModeTunnel, "lan": domain.ModeLAN} {
		if code, _, stderr := runCLI(t, "mode", "-socket", socket, arg); code != exitOK || node.Status().Mode != domain.Mode(mode) {
			t.Errorf("mode %s: exit %d, mode %q\n%s", mode, code, node.Status().Mode, stderr)
		}
		if code, stdout, _ := runCLI(t, "mode", "-socket", socket); code != exitOK || stdout != "mode: "+arg+"\n" {
			t.Errorf("after mode %s: exit %d, %q", mode, code, stdout)
		}
	}
}

func TestAddressRulesAreChangedOneAtATimeAndListed(t *testing.T) {
	socket := serveStatus(t, agenttest.New(t, connectedDevice()))
	for _, step := range []struct {
		args []string
		want string
	}{
		{nil, ""},
		{[]string{"192.0.2.0/24", "direct"}, "192.0.2.0/24 direct\n"},
		{[]string{"192.0.2.7", "tunnel"}, "192.0.2.7/32 tunnel\n192.0.2.0/24 direct\n"},
		{[]string{"192.0.2.0/24", "block"}, "192.0.2.7/32 tunnel\n192.0.2.0/24 block\n"},
		{nil, "192.0.2.7/32 tunnel\n192.0.2.0/24 block\n"},
		{[]string{"192.0.2.7", "remove"}, "192.0.2.0/24 block\n"},
		{[]string{"192.0.2.0/24", "remove"}, ""},
	} {
		if code, stdout, stderr := runCLI(t, append([]string{"address", "-socket", socket}, step.args...)...); code != exitOK || stdout != step.want {
			t.Errorf("address %v: exit %d, %q, want %q\n%s", step.args, code, stdout, step.want, stderr)
		}
	}
}

func TestTheExitAndTheTransportsArePickedByName(t *testing.T) {
	st := connectedDevice()
	st.Exits, st.Exit = []string{"exit2", "exit1"}, "exit2"
	st.EntryNodes = []agent.EntryNodeStatus{
		{ID: netmap.NodeID{1}, Name: "entry", Transports: []agent.EntryNodeTransport{{Name: "reality"}, {Name: "udp"}, {Name: "xhttp", FallbackOnly: true}}},
		{ID: netmap.NodeID{2}, Name: "other", Transports: []agent.EntryNodeTransport{{Name: "udp"}}},
	}
	socket := serveStatus(t, agenttest.New(t, st))
	const offered = "; the space's order: reality, udp, xhttp (fallback only)\nother: automatic; the space's order: udp\n"
	for _, c := range []struct {
		set  []string
		show string
		want string
	}{
		{nil, "exit", "* exit2\n  exit1\n"},
		{[]string{"exit", "-socket", socket, "exit1"}, "exit", "  exit2\n* exit1\n"},
		{[]string{"exit", "-socket", socket, "-auto"}, "exit", "* exit2\n  exit1\n"},
		{[]string{"transport", "-socket", socket, "entry", "udp", "reality"}, "transport", "entry: udp, reality" + offered},
		{[]string{"transport", "-socket", socket, "entry", "off"}, "transport", "entry: off" + offered},
		{[]string{"transport", "-socket", socket, "entry", "automatic"}, "transport", "entry: automatic" + offered},
	} {
		if c.set != nil {
			if code, stdout, stderr := runCLI(t, c.set...); code != exitOK {
				t.Errorf("%v: exit %d\n%s%s", c.set, code, stdout, stderr)
			}
		}
		if code, stdout, stderr := runCLI(t, c.show, "-socket", socket); code != exitOK || stdout != c.want {
			t.Errorf("%s after %v: exit %d, printed %q, want %q\n%s", c.show, c.set, code, stdout, c.want, stderr)
		}
	}
	if code, _, stderr := runCLI(t, "transport", "-socket", socket, "nowhere", "udp"); code != exitUsage || !regexp.MustCompile(`\[unknown_node\]`).MatchString(stderr) {
		t.Errorf("a server that isn't there: exit %d, %s", code, stderr)
	}
}
