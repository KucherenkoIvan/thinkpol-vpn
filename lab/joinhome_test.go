//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// homesSpec has two home computers, of which device-c lets others in.
const homesSpec = `space: {name: home, ipv4: 100.64.0.0/10, stun: ["SITE:3478"], nostr: ["wss://www.example.net"]}
nodes:
  - {name: device-c, ingress: true}
  - {name: device-a}
paths:
  - [device-a, device-c]
links:
  - {between: [device-a, device-c], transports: [p2p]}
rules:
  - default -> block
`

// buildHomes makes the space by spec, whose nodes meet at site.
func (s *m0Space) buildHomes(t *testing.T, site, spec string) []byte {
	t.Helper()
	s.builder.MustExec(t, "sh", "-ec", `echo "$1 www.example.net" >>/etc/hosts
		mkdir -p /tmp/m0 && cd /tmp/m0
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys device-a device-c >/dev/null`, "sh", site)
	s.builder.WriteFile(t, s.spec, []byte(strings.ReplaceAll(spec, "SITE", site)))
	envelope, _ := s.build(t)
	return envelope
}

// TestAMachineJoinsAtAHomeComputer: three homes, no server. device-b joins by a link to
// device-c, which the admin makes there or at another node. A copy of the link hears before
// the approval that it was used, and nothing once device-b is in, which it doesn't disturb.
// device-c stays away from the Nostr relay then.
func TestAMachineJoinsAtAHomeComputer(t *testing.T) {
	t.Parallel()
	for name, admins := range map[string]string{"the admin's own": deviceC, "another node": lab.DeviceA} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, _ := threeHomes(t, "p2phome.yaml") // its network; the space's folder is the admin's here
			home, member, machine, copier := l.Node(deviceC), l.Node(lab.DeviceA), l.Node(lab.DeviceB), l.Node("neighbor")
			home4, member4, own4 := netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("100.64.0.2"), netip.MustParseAddr("100.64.0.3")
			site := l.Node(lab.Internet).IPv4(lab.NetServers).String()
			space := &m0Space{builder: l.Node(admins), spec: "/tmp/m0/spec.yaml"}
			envelope := space.buildHomes(t, site, homesSpec)
			for _, n := range []*lab.Node{home, member} {
				space.install(t, n, n.Name, envelope)
				configure(t, n, `{"mode": "lan", "ingress": {}}`)
				startUp(t, n)
			}
			reaches(t, member, home4, homesMeet)
			for _, n := range []*lab.Node{machine, copier} {
				startUp(t, n)
				waitStatus(t, n, problem("no_space"))
			}

			link := space.newLink(t, "ann", deviceC)
			began := time.Now()
			window := machine.Start(t, "thinkpol", "join", link, "-name", "anns-laptop", "-tunnel=false")
			code := shownCode(t, window)
			t.Logf("the join code shows after %v", time.Since(began))
			space.asks(t, code)
			ends(t, copier.Start(t, "thinkpol", "join", link), false, "already used")

			began = time.Now()
			space.mustTpolAdmin(t, append([]string{"link", "approve", "ann", "-name", "anns-laptop"}, strings.Fields(code)...)...)
			ends(t, window, true, "Joined.")
			reaches(t, machine, home4, homesMeet)
			t.Logf("in %v after the approval", time.Since(began))
			reaches(t, home, own4, time.Minute)
			reaches(t, member, home4, time.Minute)
			reaches(t, home, member4, time.Minute)

			lab.Eventually(t, 3*time.Minute, func() error {
				out, err := execRead(home, execTimeout, "ss", "-Hnt", "state", "established", "dst", site)
				if err == nil && strings.TrimSpace(out) != "" {
					err = fmt.Errorf("device-c is still at the relay: %s", out)
				}
				return err
			})
			late := copier.Start(t, "thinkpol", "join", link)
			out := machine.MustExec(t, "ping", "-c", "45", "-W", "2", home4.String())
			got := regexp.MustCompile(`(\d+) received`).FindStringSubmatch(out)
			if got == nil {
				t.Fatalf("ping said %s", out)
			}
			if n, _ := strconv.Atoi(got[1]); n < 40 { // the links lose some
				t.Errorf("a copy of the link disturbs the machine:\n%s", out)
			}
			select {
			case <-late.Done():
				t.Errorf("the used link got an answer:\n%s", late.Output())
			default:
				if joinCode.MatchString(late.Output()) {
					t.Errorf("the used link opened a place:\n%s", late.Output())
				}
			}
		})
	}
}

// TestJoiningAtAHomeComputerTakesSeconds: device-c is behind a home router that opens no
// port, 40 ms away with the lab's loss. The times are from the link opened to the digits, from
// the approval to a device that is connected, and from a map's publishing to its use there.
func TestJoiningAtAHomeComputerTakesSeconds(t *testing.T) {
	t.Parallel()
	l, _ := closedHomes(t, "p2phome.yaml")
	home, machine := l.Node(deviceC), l.Node(lab.DeviceB)
	site := l.Node(lab.Internet).IPv4(lab.NetServers).String()
	space := &m0Space{builder: home, spec: "/tmp/m0/spec.yaml"}
	space.install(t, home, home.Name, space.buildHomes(t, site, homesSpec))
	configure(t, home, `{"mode": "lan", "ingress": {}}`)
	const realPoll = "THINKPOL_LAB_MAP_POLL=5s" // as it is outside the lab
	startUpEnv(t, home, realPoll)
	waitStatus(t, home, tunnelRunning)
	startUpEnv(t, machine, realPoll)
	waitStatus(t, machine, problem("no_space"))

	link := space.newLink(t, "ann", deviceC)
	took := func(what string, since time.Time, aim time.Duration) {
		d := time.Since(since)
		t.Logf("%s: %v", what, d.Round(100*time.Millisecond))
		if d > aim {
			t.Errorf("%s took %v, longer than %v", what, d, aim)
		}
	}
	opened := time.Now()
	window := machine.Start(t, "thinkpol", "join", link, "-tunnel=false")
	code := shownCode(t, window)
	took("the digits", opened, 10*time.Second)
	space.asks(t, code)

	approved := time.Now()
	space.mustTpolAdmin(t, append([]string{"link", "approve", "ann"}, strings.Fields(code)...)...)
	ends(t, window, true, "Joined.")
	reaches(t, machine, netip.MustParseAddr("100.64.0.1"), homesMeet)
	took("connected", approved, 5*time.Second)

	next, version := space.build(t)
	home.WriteFile(t, "/tmp/next.bin", next)
	published := time.Now()
	if err := startRole(t, home, "hand-in", "/tmp/next.bin").Err(); err != nil {
		t.Fatal(err)
	}
	waitStatusFor(t, machine, time.Minute, nil, mapApplied(version))
	took("the new map", published, 5*time.Second)
}

// TestJoiningWaitsForTheMap: something on the home computer keeps the map's port shut. The
// machine says so, over a restart of either side too, and goes on by itself once it is open.
// It asked for the tunnel and the kill
// switch, and is approved without.
func TestJoiningWaitsForTheMap(t *testing.T) {
	t.Parallel()
	l, _ := closedHomes(t, "p2phome.yaml")
	home, machine := l.Node(deviceC), l.Node(lab.DeviceB)
	site := l.Node(lab.Internet).IPv4(lab.NetServers).String()
	space := &m0Space{builder: home, spec: "/tmp/m0/spec.yaml"}
	space.install(t, home, home.Name, space.buildHomes(t, site, homesSpec))
	configure(t, home, `{"mode": "lan", "ingress": {}}`)
	home.MustExec(t, "sh", "-ec", fmt.Sprintf(`nft add table inet shut
		nft add chain inet shut in '{ type filter hook input priority 0; }'
		nft add rule inet shut in tcp dport %d drop`, blobs.Port))
	serving := startUp(t, home)
	waitStatus(t, home, tunnelRunning)
	service := startUp(t, machine)
	waitStatus(t, machine, problem("no_space"))

	window := machine.Start(t, "thinkpol", "join", space.newLink(t, "ann", deviceC))
	code := shownCode(t, window)
	space.asks(t, code)
	space.mustTpolAdmin(t, append([]string{"link", "approve", "ann", "-tunnel=false"}, strings.Fields(code)...)...)
	saysNoMap := func() {
		t.Helper()
		since := time.Now()
		lab.Eventually(t, 2*time.Minute, func() error {
			if !strings.Contains(window.Output(), "map doesn't come") {
				return fmt.Errorf("the window says %q", window.Output())
			}
			return nil
		})
		t.Logf("said after %v", time.Since(since).Round(time.Second))
	}
	saysNoMap()
	_ = serving.Stop()
	startUp(t, home)
	_ = service.Stop()
	startUp(t, machine)
	waitStatus(t, machine, problem("joining"))
	window = machine.Start(t, "thinkpol", "join")
	saysNoMap()
	home.MustExec(t, "nft", "delete", "table", "inet", "shut")
	ends(t, window, true, "Joined.")
	if st := waitStatus(t, machine, tunnelRunning); st.Mode != "lan" {
		t.Errorf("mode %q, approved without the tunnel", st.Mode)
	}
}
