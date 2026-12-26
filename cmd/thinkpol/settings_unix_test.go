//go:build unix

package main

import (
	"cmp"
	"context"
	"regexp"
	"sync"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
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

func (n *settingNode) SetExit(_ context.Context, exit string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.st.Exit = cmp.Or(exit, n.st.Exits[0])
	return nil
}

func (n *settingNode) SetTransport(_ context.Context, relay netmap.NodeID, transport string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	for i, r := range n.st.Relays {
		if r.ID == relay {
			n.st.Relays[i].Picked = transport
			return nil
		}
	}
	return agent.ErrUnknownNode
}

func TestTheExitAndTheTransportsArePickedByName(t *testing.T) {
	node := &settingNode{exitNode: exitNode{st: connectedDevice(t).st}}
	node.st.Exits, node.st.Exit = []string{"nl", "de"}, "nl"
	node.st.Relays = []agent.RelayStatus{
		{ID: netmap.NodeID{1}, Name: "entry", Transports: []agent.RelayTransport{{Name: "reality"}, {Name: "udp"}, {Name: "xhttp", FallbackOnly: true}}},
		{ID: netmap.NodeID{2}, Name: "other", Transports: []agent.RelayTransport{{Name: "udp"}}},
	}
	socket := serveStatus(t, node)
	for _, c := range []struct {
		set  []string
		show string
		want string
	}{
		{nil, "exit", "* nl\n  de\n"},
		{[]string{"exit", "-socket", socket, "de"}, "exit", "  nl\n* de\n"},
		{[]string{"exit", "-socket", socket, "-auto"}, "exit", "* nl\n  de\n"},
		{[]string{"transport", "-socket", socket, "entry", "udp"}, "transport", "entry: reality, udp (picked), xhttp (fallback only)\nother: udp\n"},
		{[]string{"transport", "-socket", socket, "entry", "auto"}, "transport", "entry: reality, udp, xhttp (fallback only)\nother: udp\n"},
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
