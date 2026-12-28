//go:build lab

package lab_test

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// adminMachine is what the page shows of a machine reached over SSH.
type adminMachine struct {
	Node, SSH, Stage, Says, Card, Address string
	CanSetUp                              bool
	Allows                                []string
	PortCheck, SiteCheck                  struct{ State, Says string }
	Steps                                 []struct{ Name, State, Says string }
}

// cutSSH runs what ssh asks for. While /run/cut is there, the connection breaks during
// each command the first time it is asked for.
const cutSSH = `#!/bin/sh
was=/run/cut/$(printf %s "$SSH_ORIGINAL_COMMAND" | sha256sum | cut -c 1-64)
if [ ! -d /run/cut ] || [ -e "$was" ]; then exec sh -c "$SSH_ORIGINAL_COMMAND"; fi
touch "$was"
exec 3<&0
sh -c "$SSH_ORIGINAL_COMMAND" <&3 &
sleep "0.$(($(ls /run/cut | wc -l) % 4))"
kill -9 $PPID
`

// TestAMachineIsSetUpOverSSH: from the admin's app alone, a bare machine with an SSH
// server becomes a node that a device reaches the internet through. While it is set up
// the connection breaks once during each of the commands. Then it is set up again,
// which changes nothing, and stops relaying. Another machine becomes a member that
// shares its network. Their addresses, the site's and the internet's are
// documentation ones: a node refuses private ones, as the lab's are.
func TestAMachineIsSetUpOverSSH(t *testing.T) {
	t.Parallel()
	const home, homeAddr = "at-home", "203.0.113.6"
	l := lab.Start(t, lab.Upstream().With(withSystemd(bare), withSystemd(home)).
		WithCleanLinks("thinkpol is uploaded again after most of the cuts, which takes minutes on a bad link").
		Only(lab.Router, lab.Server1, lab.DeviceA, lab.DeviceB, lab.Internet, lab.Camouflage, bare, home))
	admin, device, machine := l.Node(lab.DeviceA), l.Node(lab.DeviceB), l.Node(bare)
	rent(t, l, admin, map[string]string{bare: bareAddr, home: homeAddr})

	space := &m0Space{builder: admin, spec: "spec.yaml", env: []string{
		"SERVER_1_IPV4=" + l.Node(lab.Server1).IPv4(lab.NetServers).String(), "SERVER_2_IPV4=192.0.2.2",
	}}
	admin.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		cp /src/lab/maps/admin.yaml spec.yaml
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys server-1 server-2 device-a device-b device-c >/dev/null`)
	first, version := space.build(t)
	for _, name := range []string{lab.Server1, lab.DeviceA, lab.DeviceB} {
		space.install(t, l.Node(name), name, first)
		startUp(t, l.Node(name))
	}
	waitStatus(t, device, mapApplied(version), linkUp)
	waitStatus(t, admin, mapApplied(version), linkUp)

	app := openAdminApp(t, admin, "/tmp/m0", "-ssh-config", "/tmp/ssh/config")
	host := bare
	see := func(want string, is func(adminMachine) bool) (m adminMachine) {
		t.Helper()
		app.see(t, 3*time.Minute, want, func(v adminView) bool {
			i := slices.IndexFunc(v.Machines, func(m adminMachine) bool { return m.SSH == host || m.SSH == "" })
			if i < 0 || !is(v.Machines[i]) {
				return false
			}
			m = v.Machines[i]
			return true
		})
		return m
	}
	resting := func(m adminMachine) bool { return m.Stage != "connecting" && m.Stage != "setting-up" }
	do := func(what, to string) {
		t.Helper()
		app.do(t, map[string]string{"do": what, "on": see("the machine", func(adminMachine) bool { return true }).Node, "to": to})
	}

	add := func() adminMachine {
		t.Helper()
		app.do(t, map[string]string{"do": "add-machine"})
		do("connect", host)
		key := see("its key", func(m adminMachine) bool { return m.Stage == "new-key" }).Says
		if real := l.Node(host).MustExec(t, "sh", "-c", "cat /etc/ssh/ssh_host_*_key.pub | while read -r k; do echo \"$k\" | ssh-keygen -lf -; done"); !strings.Contains(real, key) {
			t.Fatalf("the app shows %s of\n%s", key, real)
		}
		do("accept-key", key)
		return see("what it found", func(m adminMachine) bool { return m.Stage == "found" })
	}
	if m := add(); m.Address != bareAddr {
		t.Errorf("found %+v", m)
	}
	for _, name := range []string{"ingress", "relay", "egress"} {
		do("switch", name)
	}
	do("machine-site", lab.CamouflageAltName)
	if m := see("that it can be set up", func(m adminMachine) bool { return m.CanSetUp }); m.PortCheck.State != "ok" || m.SiteCheck.State != "ok" {
		t.Errorf("%+v", m)
	}
	// The look and the site's check leave the machine as it was.
	machine.MustExec(t, "sh", "-ec", "rm -r /var/lib/thinkpol-setup; ! ls -d /usr/local/bin/thinkpol /etc/thinkpol /var/lib/thinkpol* 2>/dev/null")

	keyFile := func() string {
		res, _ := execResult(machine, execTimeout, "cat", "/var/lib/thinkpol/space/node.key")
		return res.Stdout
	}
	cut := map[string]bool{} // the steps
	cutOff := func(m adminMachine) {
		t.Logf("%s, %s, %v", m.Card, m.Says, m.Steps)
		for _, s := range m.Steps {
			cut[s.Name] = cut[s.Name] || s.State == "bad"
		}
	}
	keys, m := "", adminMachine{}
	machine.MustExec(t, "mkdir", "/run/cut")
	for m.Card != "ready" {
		do("set-up", "")
		m = see("an end of it", resting)
		cutOff(m)
		if keys != "" && keyFile() != keys {
			t.Fatal("cut off, it has other keys")
		}
		keys = keyFile()
		if out := machine.MustExec(t, "ss", "-Hlntup"); strings.Contains(out, "thinkpol") {
			t.Fatalf("it listens before its first map:\n%s", out)
		}
	}

	id := m.Node
	named := func(name string) string {
		return app.see(t, time.Minute, name, func(v adminView) bool { return v.named(name).ID != "" }).named(name).ID
	}
	app.do(t, map[string]string{"do": "pull", "layer": "network", "on": named(lab.DeviceB), "to": id})
	app.do(t, map[string]string{"do": "exit", "on": named(lab.DeviceB), "to": id})
	app.do(t, map[string]string{"do": "publish"})
	brought := func(m adminMachine) bool { return resting(m) && m.Card != "ready" && m.Says != "it has no map yet" }
	for m = see("an end of its first map", brought); m.Card != ""; m = see("an end of it", brought) {
		cutOff(m)
		do("set-up", "")
	}
	if len(cut) == 0 {
		t.Error("it was never cut off")
	}
	for name, was := range cut {
		if !was && !strings.HasPrefix(name, "Answers as ") { // that isn't asked over SSH
			t.Errorf("it was never cut off at %q", name)
		}
	}
	machine.MustExec(t, "rm", "-r", "/run/cut")
	leavesBy(t, device, bare)
	seenAs(t, device, bareAddr)

	// All that could be another: files, the service's process and how thinkpol is set.
	state := func() string {
		return machine.MustExec(t, "sh", "-ec", `systemctl show -p MainPID -p NRestarts thinkpol.service systemd-journald.service
			find /etc /usr/local /var/lib/thinkpol /var/lib/systemd -xdev -type f -printf '%p %T@ %m %u\n' | grep -v '/state/\|/timesync/\|thinkpol/[^/]*\.db' | sort`)
	}
	before := state()
	do("set-up", "")
	see("it done again", func(m adminMachine) bool { return resting(m) && m.Card == "" })
	if after := state(); after != before {
		t.Errorf("set up again, it isn't as it was:\n%s", changedLines(before, after))
	}
	if keyFile() != keys {
		t.Error("it has other keys")
	}

	do("switch", "relay")
	app.do(t, map[string]string{"do": "publish"})
	lab.Eventually(t, time.Minute, func() error {
		if got, err := execRead(machine, pollTimeout, "/usr/local/bin/thinkpol", "config", "allow"); strings.TrimSpace(got) != "egress,ingress" {
			return fmt.Errorf("it allows %q: %v", got, err)
		}
		return nil
	})
	leavesBy(t, device, bare)

	if log := machine.MustExec(t, "journalctl", "-u", "thinkpol.service", "--no-pager"); !strings.Contains(log, "map applied") {
		t.Errorf("no log of thinkpol to look for:\n%s", log)
	}
	// Older logs stay, and nothing of ours is in them.
	machine.MustExec(t, "sh", "-ec", `ls /var/log/journal/*/system.journal >/dev/null
		if journalctl -D /var/log/journal -u thinkpol.service -o cat -q | grep .; then exit 1; fi
		if grep -rl 'map applied' /var/log /var/tmp /tmp; then exit 1; fi`)
	noSpaceKeys(t, admin, machine)

	machine.MustExec(t, "sh", "-ec", "rm /etc/ssh/ssh_host_* && ssh-keygen -A && systemctl restart ssh && pkill -f '[s]shd: root'")
	do("connect", bare)
	if m := see("another machine there", func(m adminMachine) bool { return m.Stage == "refused" }); m.Says != "its host key has changed" {
		t.Errorf("%+v", m)
	}

	// One at home shares its network, so it is a member, and connects.
	host = home
	add()
	do("switch", "lan")
	do("set-up", "")
	m = see("it set up", func(m adminMachine) bool { return m.Card == "ready" })
	app.do(t, map[string]string{"do": "pull", "layer": "network", "on": m.Node, "to": named(lab.Server1)})
	app.see(t, 2*time.Minute, "that the map before is everywhere", func(v adminView) bool { return !v.Publishing })
	app.do(t, map[string]string{"do": "publish"})
	if m := see("an end of its first map", brought); m.Card != "" {
		t.Fatalf("%+v", m)
	}
	member := l.Node(home)
	waitStatus(t, member, linkUp)
	// As if it had gone down before it was told to connect.
	member.MustExec(t, "sh", "-ec", "/usr/local/bin/thinkpol connect-on-boot off && /usr/local/bin/thinkpol disconnect")
	do("set-up", "")
	if m := see("an end of it", brought); m.Card != "" {
		t.Fatalf("%+v", m)
	}
	member.MustExec(t, "systemctl", "restart", "thinkpol.service")
	waitStatus(t, member, linkUp)
	// In tunnel its answers to ssh would go through the space.
	member.MustExec(t, "sed", "-i", `s/"mode": "lan"/"mode": "tunnel"/`, "/etc/thinkpol/config.json")
	do("set-up", "")
	if m := see("an end of it", brought); m.Card != "cut off half way" {
		t.Errorf("with another mode: %+v", m)
	}
}

const bare, bareAddr, internetAddr = "rented", "203.0.113.5", "203.0.113.80"

func withSystemd(name string) lab.NodeSpec {
	return lab.NodeSpec{Name: name, Networks: []string{lab.NetServers}, Gateway: lab.Router, Systemd: true}
}

// rent puts the machines, the one named bare among them, on the internet with a site
// beside them, and lets the admin's ssh in.
func rent(t *testing.T, l *lab.Lab, admin *lab.Node, machines map[string]string) {
	t.Helper()
	internet, addrs := l.Node(lab.Internet), maps.Clone(machines)
	addrs[lab.Router], addrs[lab.Internet] = "203.0.113.254", internetAddr
	for name, addr := range addrs {
		n := l.Node(name)
		n.MustExec(t, "ip", "addr", "add", addr+"/24", "dev", n.Interface(lab.NetServers))
	}
	internet.Start(t, "socat", "TCP-LISTEN:443,reuseaddr,fork", "TCP:"+lab.StartCamouflage(t, l)[0].String())
	internet.Start(t, "socat", "TCP-LISTEN:5001,reuseaddr,fork", "SYSTEM:echo $SOCAT_PEERADDR")
	waitListeners(t, internet, 443, 1)
	waitListeners(t, internet, 5001, 1)
	l.Node(bare).MustExec(t, "sh", "-ec", "echo "+internetAddr+" "+lab.CamouflageAltName+" >>/etc/hosts")

	admin.MustExec(t, "sh", "-ec", "mkdir -p /tmp/ssh && ssh-keygen -q -t ed25519 -N '' -f /tmp/ssh/key")
	for name, addr := range machines {
		admin.MustExec(t, "sh", "-ec", `printf 'Host %s\n HostName %s\n User root\n IdentityFile /tmp/ssh/key\n' "$@" >>/tmp/ssh/config`, "sh", name, addr)
		startSSH(t, admin, l.Node(name))
	}
}

// seenAs wants the internet to see the device under that address.
func seenAs(t *testing.T, device *lab.Node, addr string) {
	t.Helper()
	out, err := execRead(device, 30*time.Second, "socat", "-u", "TCP:"+internetAddr+":5001,connect-timeout=20", "-")
	if strings.TrimSpace(out) != addr {
		t.Errorf("the internet saw %q, not %s: %v", out, addr, err)
	}
}

// startSSH gives a machine that keeps its log on disk, as many do, an SSH server that
// the admin's key opens.
func startSSH(t *testing.T, admin, machine *lab.Node) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := machine.WaitBooted(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			res, _ := execResult(machine, execTimeout, "journalctl", "--no-pager", "-n", "200", "-o", "short-precise")
			t.Logf("%s's journal:\n%s", machine.Name, res.Stdout)
		}
	})
	machine.WriteFile(t, "/root/.ssh/authorized_keys", []byte(admin.MustExec(t, "cat", "/tmp/ssh/key.pub")))
	machine.WriteFile(t, "/usr/local/sbin/cut-ssh", []byte(cutSSH))
	machine.WriteFile(t, "/etc/ssh/sshd_config.d/lab.conf", []byte("ForceCommand /usr/local/sbin/cut-ssh\n"))
	machine.MustExec(t, "sh", "-ec", `chmod 700 /root /root/.ssh /usr/local/sbin/cut-ssh
		chown -R root:root /root
		mkdir -p /var/log/journal && systemctl restart systemd-journald
		systemctl start ssh`)
}

func changedLines(before, after string) string {
	was := strings.Split(before, "\n")
	return strings.Join(slices.DeleteFunc(strings.Split(after, "\n"), func(l string) bool { return slices.Contains(was, l) }), "\n")
}

// noSpaceKeys looks for the admin's private keys in all the files of the machine.
func noSpaceKeys(t *testing.T, admin, machine *lab.Node) {
	t.Helper()
	private := admin.MustExec(t, "sh", "-ec", `cd /tmp/m0/keys && cat space.key recovery.key
		sed 2d /tmp/ssh/key # the second line is the same in every such key`)
	public := admin.MustExec(t, "sh", "-ec", "cd /tmp/m0/keys && cat *.pub")
	var secrets []string
	for _, value := range regexp.MustCompile(`[A-Za-z0-9+/=_-]{40,}`).FindAllString(private, -1) {
		if !strings.Contains(public, value) {
			secrets = append(secrets, value)
		}
	}
	if len(secrets) < 3 {
		t.Fatalf("only %d keys to look for", len(secrets))
	}
	for _, s := range secrets {
		res, _ := execResult(machine, execTimeout, "grep", "-rlF", "--exclude-dir=proc", "--exclude-dir=sys", "--exclude-dir=src", "--exclude-dir=opt", "--exclude-dir=dev", "-e", s, "/etc", "/var", "/root", "/run", "/tmp", "/usr/local")
		if res.Stdout != "" {
			t.Errorf("a key of the admin's is in %s", res.Stdout)
		}
	}
}
