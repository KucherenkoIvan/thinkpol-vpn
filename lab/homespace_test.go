//go:build lab

package lab_test

import (
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestASpaceOfTwoHomes: two home computers behind different routers, and no server. In the
// admin's app on one of them a space is begun from an empty folder, with that computer
// alone in its first map. Its owner allows ingress, the other joins by a link, asking for the
// tunnel as it does by itself, and keeps its internet.
func TestASpaceOfTwoHomes(t *testing.T) {
	t.Parallel()
	l, _ := threeHomes(t, "p2phome.yaml") // its network alone
	home, friend := l.Node(deviceC), l.Node(lab.DeviceB)
	site := l.Node(lab.Internet).IPv4(lab.NetServers).String()
	home.MustExec(t, "sh", "-ec", `echo "$1 www.example.net" >>/etc/hosts; mkdir -m 700 /tmp/space`, "sh", site)
	configure(t, home)
	running := startUp(t, home)
	waitStatus(t, home, problem("no_space"))

	app := openAdminApp(t, home, "/tmp/space")
	do := func(what, on, to string) string {
		t.Helper()
		return app.do(t, map[string]string{"do": what, "on": on, "to": to})
	}
	lacks := func(part string) {
		t.Helper()
		app.see(t, time.Minute, "that it lacks "+part, func(v adminView) bool { return v.Lacks == part })
	}
	lacks("name")
	do("name-space", "", "home")
	lacks("keys")
	var recovery recoveryKey
	if err := json.Unmarshal([]byte(home.MustExec(t, "curl", "-sS", "--fail", "-m", "10", "-b", app.jar, app.origin+"/api/recovery-key?key="+app.key)), &recovery); err != nil {
		t.Fatal(err)
	}
	do("have-recovery-key", recovery.Space, "")
	lacks("computer")
	app.do(t, map[string]any{"do": "add-computer", "lan": true})
	here := app.see(t, time.Minute, "this computer", func(v adminView) bool { return v.Lacks == "" && len(v.Nodes) == 1 }).Nodes[0].ID
	do("switch-here", here, "ingress")
	// the public ones aren't in the lab
	app.do(t, map[string]string{"do": "default", "option": "stun", "to": site + ":3478"})
	app.do(t, map[string]string{"do": "default", "option": "nostr", "to": "wss://www.example.net"})
	do("publish", "", "")
	app.see(t, time.Minute, "the first map here, and what to run for ingress", func(v adminView) bool {
		return v.Problem == "" && v.Version == 1 && v.UpToDate == 1 && !v.Unsent && v.Allow != ""
	})
	home.MustExec(t, "thinkpol", "config", "allow", "+ingress")
	if err := running.Stop(); err != nil {
		t.Fatal(err)
	}
	startUp(t, home)
	app.see(t, time.Minute, "that ingress is allowed", func(v adminView) bool { return v.Problem == "" && v.UpToDate == 1 && v.Allow == "" })

	configure(t, friend)
	startUp(t, friend)
	waitStatus(t, friend, problem("no_space"))
	device := do("add", "", "")
	app.do(t, map[string]string{"do": "pull", "layer": "network", "on": device, "to": here})
	link := app.see(t, time.Minute, "a link", func(v adminView) bool {
		return v.named("laptop").InviteURL != "" || v.named("laptop-2").InviteURL != ""
	})
	url := link.named("laptop").InviteURL + link.named("laptop-2").InviteURL
	window := friend.Start(t, "thinkpol", "join", url)
	code := shownCode(t, window)
	app.see(t, 90*time.Second, "the join code "+code, func(v adminView) bool {
		return v.named("laptop").JoinCode == code || v.named("laptop-2").JoinCode == code
	})
	do("approve", device, code)
	ends(t, window, true, "Joined.")
	v := app.see(t, time.Minute, "both in the space", func(v adminView) bool { return v.Version == 2 && len(v.Nodes) == 2 })
	for _, n := range v.Nodes {
		if n.ID != here {
			reaches(t, home, netip.MustParseAddr(n.IPv4), 3*time.Minute)
		} else {
			reaches(t, friend, netip.MustParseAddr(n.IPv4), 3*time.Minute)
		}
	}
	reaches(t, friend, netip.MustParseAddr(site), time.Minute)
}
