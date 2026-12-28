//go:build lab

package lab_test

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// adminApp is the admin's app as its page uses it.
type adminApp struct {
	node             *lab.Node
	serving          *lab.Process
	origin, key, jar string
}

// adminView is what the page draws, as far as the test looks.
type adminView struct {
	Lacks      string
	Problem    string
	Allow      string
	Version    int
	Known      int
	UpToDate   int
	Publishing bool
	Unsent     bool
	RestoredOf int64
	Backup     struct{ Of int64 }
	CantBuild  string
	Changes    []struct{ ID string }
	Nodes      []adminNode
	Machines   []adminMachine
}

type adminNode struct{ ID, Name, IPv4, InviteURL, JoinCode string }

func (v adminView) named(name string) adminNode {
	for _, n := range v.Nodes {
		if n.Name == name {
			return n
		}
	}
	return adminNode{}
}

// openAdminApp starts the app in the space's folder on n and opens its link, as a
// browser does.
func openAdminApp(t *testing.T, n *lab.Node, dir string, flags ...string) *adminApp {
	t.Helper()
	serving := n.Start(t, append(append([]string{"tpol-admin", "serve", "-no-open"}, flags...), dir)...)
	link := said(t, serving, 1, `^(http://\S+)/open\?token=\S+$`)
	a := &adminApp{node: n, serving: serving, origin: link[1], jar: "/tmp/cookies"}
	page := n.MustExec(t, "curl", "-sS", "--fail", "-m", "10", "-c", a.jar, link[0])
	key := regexp.MustCompile(`data-key="(\w+)"`).FindStringSubmatch(page)
	if key == nil {
		t.Fatalf("the link opens %q", page)
	}
	a.key = key[1]
	return a
}

// see waits for a view that is as wanted.
func (a *adminApp) see(t *testing.T, timeout time.Duration, want string, is func(adminView) bool) adminView {
	t.Helper()
	var v adminView
	views := "1"
	lab.Eventually(t, timeout, func() error {
		// The stream says all at once, and again after a change: the next look waits for one.
		res, _ := execResult(a.node, pollTimeout, "bash", "-c", `exec 3< <(exec curl -sSN -m 2 "${@:2}"); grep -m "$1" '^data:' <&3; kill $!`,
			"bash", views, "-b", a.jar, a.origin+"/api/view?key="+a.key)
		i := strings.LastIndex(res.Stdout, "data:")
		if i < 0 {
			return fmt.Errorf("no view: %s%s", res.Stdout, res.Stderr)
		}
		last := strings.TrimPrefix(res.Stdout[i:], "data:")
		views = "2"
		v = adminView{}
		if err := json.Unmarshal([]byte(last), &v); err != nil {
			return err
		}
		if !is(v) {
			return fmt.Errorf("the app doesn't show %s: %s", want, last)
		}
		return nil
	})
	return v
}

// do is one thing the admin does on the canvas, and returns the id of a node it adds.
func (a *adminApp) do(t *testing.T, action any) (added string) {
	t.Helper()
	body, _ := json.Marshal(action)
	res, err := execResult(a.node, execTimeout, "curl", "-sS", "--fail-with-body", "-m", "60", "-b", a.jar, "-d", string(body), a.origin+"/api/actions?key="+a.key)
	if err != nil {
		t.Fatalf("%s: %v\n%s", body, err, res.Stdout)
	}
	var answer struct{ Added string }
	if err := json.Unmarshal([]byte(res.Stdout), &answer); err != nil {
		t.Fatal(err)
	}
	return answer.Added
}

// leavesBy wants the device's traffic to go through server. A path is chosen for a
// packet, so there has to be one.
func leavesBy(t *testing.T, device *lab.Node, server string) {
	t.Helper()
	pings := device.Start(t, "ping", "-i", "0.2", "203.0.113.1")
	waitStatus(t, device, linkUp, via(server))
	_ = pings.Stop()
}

// letIn has a machine that has only thinkpol join by a link made on the canvas, through
// that server, which is its exit node too.
func letIn(t *testing.T, app *adminApp, machine *lab.Node, server string) {
	t.Helper()
	waitStatus(t, machine, problem("no_space"))
	id := app.do(t, map[string]string{"do": "add"})
	app.do(t, map[string]string{"do": "rename", "on": id, "to": machine.Name})
	app.do(t, map[string]string{"do": "pull", "layer": "network", "on": id, "to": server})
	app.do(t, map[string]string{"do": "exit", "on": id, "to": server})
	v := app.see(t, time.Minute, "a link that the server knows", func(v adminView) bool {
		return v.named(machine.Name).InviteURL != "" && v.UpToDate == v.Known && !v.Publishing
	})
	window := machine.Start(t, "thinkpol", "join", v.named(machine.Name).InviteURL)
	code := shownCode(t, window)
	app.see(t, 90*time.Second, "the join code "+code, func(v adminView) bool { return v.named(machine.Name).JoinCode == code })
	app.do(t, map[string]string{"do": "approve", "on": id, "to": code})
	ends(t, window, true, "Joined.")
}

// TestTheAdminAppPublishes: tpol-admin serve opens a space of two servers and three
// devices on one of them. The admin gives another device the other exit node and
// publishes; every machine runs the new map, and that device's traffic goes through
// that server. Then a machine that has only thinkpol joins by a link made on the
// canvas. All of it through the app's own API, over links with delay and loss.
func TestTheAdminAppPublishes(t *testing.T) {
	t.Parallel()
	const deviceC = "device-c"
	device := func(name string) lab.NodeSpec {
		return lab.NodeSpec{Name: name, Networks: []string{lab.NetDevices}, Gateway: lab.Router}
	}
	l := lab.Start(t, lab.Standard().With(device(deviceC), device(laptop)).
		Only(lab.Router, lab.Server1, lab.Server2, lab.DeviceA, lab.DeviceB, deviceC, laptop))
	admin, friend := l.Node(lab.DeviceA), l.Node(lab.DeviceB)
	space := &m0Space{builder: admin, spec: "spec.yaml", env: []string{
		"SERVER_1_IPV4=" + l.Node(lab.Server1).IPv4(lab.NetServers).String(),
		"SERVER_2_IPV4=" + l.Node(lab.Server2).IPv4(lab.NetServers).String(),
	}}
	names := []string{lab.Server1, lab.Server2, lab.DeviceA, lab.DeviceB, deviceC}
	admin.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		cp /src/lab/maps/admin.yaml spec.yaml
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys "$@" >/dev/null`, "sh", names[0], names[1], names[2], names[3], names[4])
	first, version := space.build(t)
	for _, name := range names {
		space.install(t, l.Node(name), name, first)
		startUp(t, l.Node(name))
	}
	app := openAdminApp(t, admin, "/tmp/m0")
	all := func(v adminView) bool { return v.Problem == "" && v.Known == 3 && v.UpToDate == 3 && !v.Publishing }
	v := app.see(t, 90*time.Second, "this machine and both servers on the first map", all)
	waitStatus(t, friend, mapApplied(version))
	leavesBy(t, friend, lab.Server1)

	app.do(t, map[string]string{"do": "exit", "on": v.named(lab.DeviceB).ID, "to": v.named(lab.Server2).ID})
	if v = app.see(t, 10*time.Second, "one change", func(v adminView) bool { return len(v.Changes) == 1 }); v.CantBuild != "" {
		t.Fatal(v.CantBuild)
	}
	app.do(t, map[string]string{"do": "publish"})
	published := func() string {
		t.Helper()
		out := space.mustTpolAdmin(t, "map", "inspect", "-keys", "keys", "map.bin").Stdout
		m := regexp.MustCompile(`(?m)^\s*version:?\s+(\d+)`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("no version in\n%s", out)
		}
		return m[1]
	}
	second := published()
	if second == version {
		t.Fatal("no new map was made")
	}
	for _, name := range names {
		waitStatusFor(t, l.Node(name), 3*time.Minute, nil, mapApplied(second))
	}
	leavesBy(t, friend, lab.Server2)
	leavesBy(t, l.Node(deviceC), lab.Server1)
	app.see(t, time.Minute, "the second map on all it knows", func(v adminView) bool { return all(v) && v.Version == 2 && len(v.Changes) == 0 })
	spec := string(space.file(t, "spec.yaml"))
	if !strings.Contains(spec, "- name: server-2 # the far one\n") || !strings.Contains(spec, "udp://${SERVER_2_IPV4}:4500") {
		t.Errorf("the spec lost what the canvas doesn't show:\n%s", spec)
	}

	machine := l.Node(laptop)
	startUp(t, machine)
	letIn(t, app, machine, v.named(lab.Server1).ID)
	last := published()
	for _, name := range append(names, laptop) {
		waitStatusFor(t, l.Node(name), 3*time.Minute, nil, mapApplied(last))
	}
	leavesBy(t, machine, lab.Server1)
	app.see(t, time.Minute, laptop+" in the space", func(v adminView) bool { return all(v) && v.named(laptop).ID != "n1" && len(v.Changes) == 0 })
}
