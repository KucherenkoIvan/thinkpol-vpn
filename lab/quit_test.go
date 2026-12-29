//go:build lab

package lab_test

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// quitAndStart: alice, a member of the group and not root, quits while connected
// with the kill switch on, under the split tunnel whose crash posture would hold
// it anyway: traffic goes direct, nothing of thinkpol's is left in the firewall,
// the routes and DNS, and systemd has no restart ahead. Her start brings it back
// as connect-on-boot says, the kill switch off. bob, outside the group, can do neither. What
// anything else ends comes back by itself, as she left it.
func quitAndStart(k *killSwitchLab) {
	t := k.t
	dev := k.dev
	dev.MustExec(t, "useradd", "-M", "-u", aliceUID, "-G", "thinkpol", "alice")
	dev.MustExec(t, "useradd", "-M", "bob")
	as := func(user string, args ...string) (lab.Result, error) {
		return execResult(dev, execTimeout, append([]string{"setpriv", "--reuid", user, "--regid", user, "--init-groups", "/usr/local/bin/thinkpol"}, args...)...)
	}
	alice := func(args ...string) {
		t.Helper()
		if res, err := as("alice", args...); err != nil {
			t.Fatalf("alice's %v: %v\n%s%s", args, err, res.Stdout, res.Stderr)
		}
	}
	property := func(name string) string {
		t.Helper()
		return strings.TrimSpace(dev.MustExec(t, "systemctl", "show", "-p", name, "--value", "thinkpol.service"))
	}
	// Not "activating", which a restart ahead is.
	down := func() {
		t.Helper()
		lab.Eventually(t, 30*time.Second, func() error {
			if got := property("ActiveState"); got != "inactive" {
				return fmt.Errorf("the service is %s", got)
			}
			return nil
		})
	}
	resolvConf := dev.MustExec(t, "cat", "/etc/resolv.conf")

	alice("split-tunnel", "off")
	alice("kill-switch", "on")
	alice("connect")
	ping(t, dev, k.s4)
	k.wantTable("before the quit", true, true)
	for _, command := range []string{"quit", "start"} {
		if res, _ := as("bob", command); res.ExitCode != 77 {
			t.Errorf("bob's %s: exit %d, want 77\n%s%s", command, res.ExitCode, res.Stdout, res.Stderr)
		}
	}
	k.state(tunnelRunning)

	alice("quit")
	// As the command returns: nothing is left for the process's end to do.
	if tables := dev.MustExec(t, "nft", "list", "tables"); strings.Contains(tables, "thinkpol") {
		t.Errorf("firewall tables left:\n%s", tables)
	}
	k.open("after the quit")
	if err := wantTUNGone(dev, execTimeout); err != nil {
		t.Error(err)
	}
	if v4, v6, err := policyRules(dev, execTimeout); err != nil || strings.Contains(v4+v6, "530") {
		t.Errorf("policy rules left (%v):\n%s%s", err, v4, v6)
	}
	if v4, v6, err := routeTableRoutes(dev, execTimeout); err != nil || strings.TrimSpace(v4+v6) != "" {
		t.Errorf("routes left (%v):\n%s%s", err, v4, v6)
	}
	if conf := dev.MustExec(t, "cat", "/etc/resolv.conf"); conf != resolvConf {
		t.Errorf("resolv.conf not restored:\n%s", conf)
	}
	down()

	if res, _ := as("bob", "start"); res.ExitCode != 77 {
		t.Errorf("bob's start: exit %d, want 77\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	down()
	alice("start")
	k.state(tunnelStopped)
	k.wantTable("started again", false, false)
	k.open("started again")
	alice("start") // it runs already

	// Anyone else's stop of the agent: systemd starts it again. Its own stop
	// isn't a failure.
	restarts := property("NRestarts")
	restarted := func() {
		t.Helper()
		lab.Eventually(t, 60*time.Second, func() error {
			if got := property("NRestarts"); got == restarts {
				return fmt.Errorf("NRestarts still %s", got)
			}
			return nil
		})
	}
	signalAgent(t, dev, "TERM", 0)
	restarted()
	k.state(tunnelStopped)
	dev.MustExec(t, "systemctl", "stop", "thinkpol.service")
	down()

	// More connections at once than the socket takes, and than systemd's default
	// limit, which would close it until root starts it again.
	dev.MustExec(t, "setpriv", "--reuid", "alice", "--regid", "alice", "--init-groups", "sh", "-c",
		"for i in $(seq 300); do curl -s -m 10 --unix-socket /run/thinkpol-start.sock http://start/ >/dev/null & done; wait")
	lab.Eventually(t, 30*time.Second, func() error {
		res, err := as("alice", "start")
		if err != nil {
			return fmt.Errorf("%w\n%s", err, res.Stderr)
		}
		return nil
	})
	k.state(tunnelStopped)

	alice("connect-on-boot", "on")
	alice("quit")
	down()
	alice("start")
	k.state(tunnelRunning)
	ping(t, dev, k.s4)
	if out := k.thinkpol("kill-switch"); !strings.HasPrefix(out, "kill-switch: off") {
		t.Errorf("connected by a start after a quit: %s", out)
	}
	// A disconnect without a quit outlives a crash.
	alice("disconnect")
	restarts = property("NRestarts")
	signalAgent(t, dev, "KILL", 0)
	restarted()
	k.state(tunnelStopped)
	alice("connect-on-boot", "off")

	// After a quit too, a boot starts it.
	alice("quit")
	down()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := dev.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	k.state(tunnelStopped)
}
