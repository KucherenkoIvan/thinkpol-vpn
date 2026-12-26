//go:build unix

package main

import (
	"context"
	"regexp"
	"sync"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// settingNode is a device that keeps the kill switch and connect-on-boot
// it is set to.
type settingNode struct {
	exitNode
	mu sync.Mutex
}

func (n *settingNode) Status() agent.Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.st
}

func (n *settingNode) SetKillSwitch(_ context.Context, on bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.st.KillSwitch.On, n.st.KillSwitch.Active = on, on
	return nil
}

func (n *settingNode) SetRouteScope(_ context.Context, scope routetable.RouteScope) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.st.RouteScope = scope
	return nil
}

func (n *settingNode) SetAddressRules(_ context.Context, own []netmap.Rule) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.st.AddressRules = own
	return nil
}

func (n *settingNode) SetConnectOnBoot(on bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.st.ConnectOnBoot = on
	return nil
}

// A setting is `<setting> [value]` (docs/design/api-overview.md,
// "Verdicts"): with no value the command prints the setting alone, with
// one it sets it and prints the status that shows it.
func TestASettingIsShownWithNoValueAndSetWithOne(t *testing.T) {
	node := &settingNode{exitNode: exitNode{st: connectedDevice(t).st}}
	node.st.KillSwitch.Enforced = true
	socket := serveStatus(t, node)
	for _, c := range []struct {
		setting    string
		shown      map[string]string // by value: what the bare command prints
		statusLine string            // the status line's head, which the value follows
	}{
		{"kill-switch", map[string]string{"off": "kill-switch: off, allow-LAN off\n", "on": "kill-switch: on, allow-LAN off (in place)\n"}, `kill switch: +`},
		{"connect-on-boot", map[string]string{"off": "connect-on-boot: off\n", "on": "connect-on-boot: on\n"}, `connect-on-boot: +`},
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
	node := &settingNode{exitNode: exitNode{st: connectedDevice(t).st}}
	socket := serveStatus(t, node)
	for mode, scope := range map[string]routetable.RouteScope{"tunnel": routetable.RouteScopeAll, "lan": routetable.RouteScopeOverlay} {
		if code, _, stderr := runCLI(t, "mode", "-socket", socket, mode); code != exitOK || node.Status().RouteScope != scope {
			t.Errorf("mode %s: exit %d, route scope %q\n%s", mode, code, node.Status().RouteScope, stderr)
		}
		if code, stdout, _ := runCLI(t, "mode", "-socket", socket); code != exitOK || stdout != "mode: "+mode+"\n" {
			t.Errorf("after mode %s: exit %d, %q", mode, code, stdout)
		}
	}
}

func TestAddressRulesAreChangedOneAtATimeAndListed(t *testing.T) {
	socket := serveStatus(t, &settingNode{exitNode: exitNode{st: connectedDevice(t).st}})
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
