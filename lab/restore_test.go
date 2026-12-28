//go:build lab

package lab_test

import (
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestASpaceIsRestoredFromABackup: the admin's computer is gone, and another device is
// off meanwhile. On a third computer the app makes the space again from the last backup
// and the recovery key, with a signing key of its own. The rented machine gets its map
// over SSH, though the old key signed one of a far higher version for it, and the device
// that was off has it from there. The next map of the old key is refused by every node. The links have delay and
// loss, and the addresses are documentation ones, as in TestAMachineIsSetUpOverSSH.
func TestASpaceIsRestoredFromABackup(t *testing.T) {
	t.Parallel()
	const dir, backups, friend, another = "/tmp/space", "/tmp/backups", "friend", "computer-2"
	device := func(name string) lab.NodeSpec {
		return lab.NodeSpec{Name: name, Networks: []string{lab.NetDevices}, Gateway: lab.Router}
	}
	l := lab.Start(t, lab.Upstream().With(withSystemd(bare), device(laptop), device(friend), device(another)).
		Only(lab.Router, laptop, friend, another, lab.Internet, lab.Camouflage, bare))
	old, computer, machine, off := l.Node(laptop), l.Node(another), l.Node(bare), l.Node(friend)
	rent(t, l, old, map[string]string{bare: bareAddr})
	oldUp := startUp(t, old)
	app, recovery, server := beginSpace(t, old, dir)
	first := app.see(t, time.Minute, "no backup", func(v adminView) bool { return v.Backup.Of == 0 })
	app.do(t, map[string]string{"do": "keep-backups", "to": backups})
	kept := func(after int64) int64 {
		t.Helper()
		return app.see(t, time.Minute, "a backup", func(v adminView) bool { return v.Backup.Of > after }).Backup.Of
	}
	of := kept(first.Backup.Of)
	offUp := startUp(t, off)
	letIn(t, app, off, server)
	of = kept(of)
	waitStatus(t, off, linkUp)
	_ = offUp.Stop()
	_ = app.serving.Stop()
	// whoever has that computer signs any version, and the machine takes it
	stolen := func(version string) []byte {
		t.Helper()
		old.MustExec(t, "sh", "-ec", `cd "$1" && tpol-admin map build -force -version "$2" -out stolen.bin spec.yaml`, "sh", dir, version)
		return fileOf(t, old, dir+"/stolen.bin")
	}
	const high, higher = "4000000000", "4000000001"
	stolen(high)
	old.MustExec(t, "tpol-admin", "map", "send", "-out", dir+"/stolen.bin")
	waitStatusFor(t, machine, 2*time.Minute, nil, mapApplied(high))
	_ = oldUp.Stop()
	backup := old.MustExec(t, "sh", "-ec", `base64 -w0 "$(ls "$1"/*.backup | tail -n 1)"`, "sh", backups)

	// the admin's own ssh reaches the machine from there as well
	computer.MustExec(t, "sh", "-ec", "mkdir -p /tmp/ssh && ssh-keygen -q -t ed25519 -N '' -f /tmp/ssh/key")
	computer.WriteFile(t, "/tmp/ssh/config", []byte(old.MustExec(t, "cat", "/tmp/ssh/config")))
	machine.MustExec(t, "sh", "-ec", `echo "$1" >>/root/.ssh/authorized_keys`, "sh", strings.TrimSpace(computer.MustExec(t, "cat", "/tmp/ssh/key.pub")))
	startUp(t, computer)
	waitStatus(t, computer, problem("no_space"))
	computer.MustExec(t, "mkdir", "-m", "700", dir)
	app = openAdminApp(t, computer, dir, "-ssh-config", "/tmp/ssh/config")
	app.do(t, map[string]string{"do": "restore-space", "backup": backup, "recoveryKey": recovery.Text})
	v := app.see(t, time.Minute, "the space of the backup", func(v adminView) bool { return v.Lacks == "computer" })
	if v.RestoredOf != of || v.named(bare).ID != server || v.named(friend).ID == "" || len(v.Changes) != 1 {
		t.Fatalf("%+v, of the map of %d", v, of)
	}
	app.do(t, map[string]any{"do": "add-computer", "tunnel": true})
	app.do(t, map[string]string{"do": "publish"})
	app.see(t, 3*time.Minute, "this computer and the machine on the next map", func(v adminView) bool {
		return v.Problem == "" && v.RestoredOf == 0 && v.Known == 2 && v.UpToDate == 2 && !v.Publishing && !v.Unsent && len(v.Changes) == 0
	})
	leavesBy(t, computer, bare)
	seenAs(t, computer, bareAddr)
	version := waitStatus(t, computer, linkUp).MapVersion

	startUp(t, off)
	waitStatusFor(t, off, 3*time.Minute, nil, mapApplied(version), linkUp)
	leavesBy(t, off, bare)

	next := stolen(higher)
	for _, n := range []*lab.Node{computer, off, machine} {
		n.WriteFile(t, "/tmp/stolen.bin", next)
		res, err := execResult(n, execTimeout, "tpol-admin", "map", "send", "-out", "/tmp/stolen.bin")
		if said := res.Stdout + res.Stderr; err == nil || !strings.Contains(said, "newer map") {
			t.Errorf("%s: a map signed with the old key: %v, %s", n.Name, err, said)
		}
	}
	for _, n := range []*lab.Node{computer, off, machine} {
		waitStatus(t, n, mapApplied(version))
	}
}
