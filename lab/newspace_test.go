//go:build lab

package lab_test

import (
	"encoding/json"
	"regexp"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// recoveryKey is as the app shows it.
type recoveryKey struct{ Space, Text string }

// beginSpace has the admin's app make a space of the computer, where thinkpol runs, and the rented machine, and
// waits for its first map on both. The computer's traffic goes out through the machine.
func beginSpace(t *testing.T, computer *lab.Node, dir string) (app *adminApp, recovery recoveryKey, server string) {
	t.Helper()
	waitStatus(t, computer, problem("no_space"))
	computer.MustExec(t, "mkdir", "-m", "700", dir)
	app = openAdminApp(t, computer, dir, "-ssh-config", "/tmp/ssh/config")
	lacks := func(part string) {
		t.Helper()
		app.see(t, time.Minute, "that it lacks "+part, func(v adminView) bool { return v.Lacks == part })
	}

	lacks("name")
	app.do(t, map[string]string{"do": "name-space", "to": "home"})
	lacks("keys")
	if err := json.Unmarshal([]byte(computer.MustExec(t, "curl", "-sS", "--fail", "-m", "10", "-b", app.jar, app.origin+"/api/recovery-key?key="+app.key)), &recovery); err != nil {
		t.Fatal(err)
	}
	app.do(t, map[string]string{"do": "have-recovery-key", "on": recovery.Space})
	lacks("computer")
	app.do(t, map[string]any{"do": "add-computer", "tunnel": true})
	here := app.see(t, time.Minute, "this computer", func(v adminView) bool { return v.Lacks == "" && len(v.Nodes) == 1 }).Nodes[0].ID

	see := func(want string, is func(adminMachine) bool) (m adminMachine) {
		t.Helper()
		app.see(t, 3*time.Minute, want, func(v adminView) bool {
			if len(v.Machines) != 1 || !is(v.Machines[0]) {
				return false
			}
			m = v.Machines[0]
			return true
		})
		return m
	}
	app.do(t, map[string]string{"do": "add-machine"})
	id := see("the machine", func(adminMachine) bool { return true }).Node
	do := func(what, to string) {
		t.Helper()
		app.do(t, map[string]string{"do": what, "on": id, "to": to})
	}
	do("connect", bare)
	do("accept-key", see("its key", func(m adminMachine) bool { return m.Stage == "new-key" }).Says)
	see("what it found", func(m adminMachine) bool { return m.Stage == "found" })
	do("switch", "ingress")
	do("switch", "egress")
	do("machine-site", lab.CamouflageAltName)
	see("that it can be set up", func(m adminMachine) bool { return m.CanSetUp })
	do("set-up", "")
	if m := see("an end of it", func(m adminMachine) bool { return m.Stage != "setting-up" }); m.Card != "ready" {
		t.Fatalf("%+v", m)
	} else {
		id = m.Node // its keys are its name now
	}

	app.do(t, map[string]string{"do": "pull", "layer": "network", "on": here, "to": id})
	app.do(t, map[string]string{"do": "exit", "on": here, "to": id})
	waitStatus(t, computer, problem("no_space"))
	app.do(t, map[string]string{"do": "publish"})
	app.see(t, 3*time.Minute, "both on the first map", func(v adminView) bool {
		return v.Problem == "" && v.Version == 1 && v.Known == 2 && v.UpToDate == 2 && !v.Publishing && !v.Unsent && len(v.Changes) == 0
	})
	return app, recovery, id
}

// TestASpaceBeginsInTheAdminApp: a computer with thinkpol in no space and an empty
// folder, and a rented machine with nothing but an SSH server. With the admin's app
// alone they become a space, and the computer reaches the internet through the machine.
// The recovery key is in no file of either. The links have delay and loss, and the
// addresses are documentation ones, as in TestAMachineIsSetUpOverSSH.
func TestASpaceBeginsInTheAdminApp(t *testing.T) {
	t.Parallel()
	const dir = "/tmp/space"
	l := lab.Start(t, lab.Upstream().
		With(withSystemd(bare), lab.NodeSpec{Name: laptop, Networks: []string{lab.NetDevices}, Gateway: lab.Router}).
		Only(lab.Router, laptop, lab.Internet, lab.Camouflage, bare))
	computer, machine := l.Node(laptop), l.Node(bare)
	rent(t, l, computer, map[string]string{bare: bareAddr})
	startUp(t, computer)
	_, recovery, _ := beginSpace(t, computer, dir)
	secret := regexp.MustCompile(`(?m)^recovery-private-key: ".*?([0-9a-f]{64})"$`).FindStringSubmatch(recovery.Text)
	if secret == nil {
		t.Fatal("the app shows no recovery key")
	}
	leavesBy(t, computer, bare)
	seenAs(t, computer, bareAddr)

	filesWith := func(n *lab.Node, text string, in ...string) string {
		res, _ := execResult(n, execTimeout, append([]string{"grep", "-rlF", "-e", text}, in...)...)
		return res.Stdout
	}
	for _, n := range []*lab.Node{computer, machine} {
		if found := filesWith(n, secret[1], "/etc", "/var", "/root", "/run", "/tmp"); found != "" {
			t.Errorf("the recovery key is on %s in %s", n.Name, found)
		}
		if filesWith(n, recovery.Space, "/etc", "/var", "/root", "/run", "/tmp") == "" {
			t.Errorf("nothing was looked through on %s", n.Name)
		}
	}
	private := regexp.MustCompile(`(?m)private-key: ".*?([0-9a-f]{64})"$`).FindAllStringSubmatch(computer.MustExec(t, "cat", "/var/lib/thinkpol/space/node.key"), -1)
	if len(private) != 2 {
		t.Errorf("the computer has %d private keys to look for", len(private))
	}
	for _, key := range private {
		if found := filesWith(computer, key[1], dir); found != "" {
			t.Errorf("a private key of the computer is in the space's folder: %s", found)
		}
	}
}
