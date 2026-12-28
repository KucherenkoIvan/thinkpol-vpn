//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

const (
	downloadPort = 5001
	leakPort     = 5002 // what else the machine sends to, by TCP, UDP and ping
)

// TestAMachineSwitchesSpaces: device-b is in "home", which has a server, with the kill switch
// on, and downloads something through it. It accepts a link to "office", two homes with no
// server, is killed while it waits for the approval and once more in the middle of a switch,
// goes back and leaves each of the two. All that while other programs on it try to send, by
// the route table and past it, and nothing of theirs leaves.
func TestAMachineSwitchesSpaces(t *testing.T) {
	t.Parallel()
	l, _ := threeHomes(t, "p2phome.yaml") // its network
	server, machine, inet := l.Node(lab.Server1), l.Node(lab.DeviceB), l.Node(lab.Internet)
	site := inet.IPv4(lab.NetServers)
	inet.Start(t, "socat", fmt.Sprintf("TCP-LISTEN:%d,reuseaddr,fork", downloadPort), "SYSTEM:while head -c 20000 /dev/zero; do sleep 0.1; done")
	for _, how := range []string{"TCP-LISTEN", "UDP-RECVFROM"} {
		inet.Start(t, "socat", fmt.Sprintf("%s:%d,reuseaddr,fork", how, leakPort), "SYSTEM:echo here")
	}
	waitListeners(t, inet, downloadPort, 1)

	homeAdmin := l.Node(lab.DeviceA)
	home := newM0Space(t, homeAdmin, server)
	home.nameHome(t, "m0.yaml")
	envelope, _ := home.build(t)
	home.install(t, server, lab.Server1, envelope)
	home.install(t, homeAdmin, lab.DeviceA, envelope)
	office := &m0Space{builder: l.Node(deviceC), spec: "/tmp/m0/spec.yaml"}
	office.install(t, office.builder, deviceC, office.buildHomes(t, site.String(),
		strings.ReplaceAll(strings.ReplaceAll(homesSpec, "name: home,", "name: office,"), "100.64.0.0/10", "100.65.0.0/16")))
	configure(t, office.builder, `{"mode": "lan", "ingress": {}}`)
	for _, n := range []*lab.Node{server, homeAdmin, office.builder} {
		startUp(t, n)
	}
	waitStatusFor(t, homeAdmin, 90*time.Second, nil, tunnelRunning, linkUp)
	inHome, inOffice := netip.MustParseAddr("100.64.0.2"), netip.MustParseAddr("100.65.0.1")

	startUp(t, machine)
	waitStatus(t, machine, problem("no_space"))
	approve := func(s *m0Space, code string) {
		t.Helper()
		s.asks(t, code)
		s.mustTpolAdmin(t, append([]string{"link", "approve", "ann", "-name", "anns-laptop"}, strings.Fields(code)...)...)
	}
	window := machine.Start(t, "thinkpol", "join", home.newLink(t, "ann", lab.Server1))
	approve(home, shownCode(t, window))
	ends(t, window, true, "Joined.")
	reaches(t, machine, inHome, 3*time.Minute)

	sent := machine.Capture(t, "")
	for _, send := range []string{
		"ping -n -i 0.2 %[1]v", "ping -n -i 0.2 -I %[2]s %[1]v",
		"while :; do nc -z -w 1 %[1]v %[3]d; echo x | socat -t 0.1 - UDP:%[1]v:%[3]d; curl -s -m 1 --interface %[2]s http://%[1]v:%[3]d; sleep 0.2; done",
	} {
		machine.Start(t, "sh", "-c", fmt.Sprintf(send+" >/dev/null 2>&1", site, machine.Interface(netHome), leakPort))
	}
	download := machine.Start(t, "sh", "-c", fmt.Sprintf("exec socat -u TCP:%v:%d,keepalive,keepidle=2,keepintvl=2,keepcnt=5 - >/dev/null", site, downloadPort))
	inet.Capture(t, fmt.Sprintf("tcp src port %d and len > 1000", downloadPort)).WaitFor(t, time.Minute, func(lab.Packet) bool { return true })

	kill := func() {
		t.Helper()
		machine.MustExec(t, "pkill", "-9", "-f", "thinkpol up")
		startUp(t, machine)
	}
	has := func(active string, names ...string) {
		t.Helper()
		lab.Eventually(t, time.Minute, func() error {
			out, err := execRead(machine, execTimeout, "thinkpol", "spaces")
			var got []string
			for line := range strings.Lines(out) {
				f := strings.Fields(line)
				if got = append(got, f[0]); (f[len(f)-1] == "active") != (f[0] == active) {
					err = fmt.Errorf("%s isn't as wanted", f[0])
				}
			}
			if slices.Sort(got); err != nil || !slices.Equal(got, names) {
				return fmt.Errorf("%w, the spaces:\n%s", err, out)
			}
			return nil
		})
	}

	window = machine.Start(t, "thinkpol", "join", office.newLink(t, "ann", deviceC))
	code := shownCode(t, window)
	select {
	case <-download.Done():
	case <-time.After(time.Minute):
		t.Error("the download goes on without its space")
	}
	has("", "home")
	kill()
	if again := shownCode(t, machine.Start(t, "thinkpol", "join")); again != code {
		t.Fatalf("another code after a crash: %s, was %s", again, code)
	}
	approve(office, code)
	reaches(t, machine, inOffice, 3*time.Minute)
	has("office", "home", "office")
	unreached(t, machine, inHome)

	machine.MustExec(t, "thinkpol", "space", "home")
	reaches(t, machine, inHome, time.Minute)
	unreached(t, machine, inOffice)
	machine.Start(t, "thinkpol", "space", "office")
	kill()
	lab.Eventually(t, time.Minute, func() error {
		_, err := execRead(machine, execTimeout, "thinkpol", "space", "office")
		return err
	})
	reaches(t, machine, inOffice, 3*time.Minute)
	machine.MustExec(t, "thinkpol", "space", "home")
	machine.MustExec(t, "thinkpol", "leave", "-yes", "office")
	has("home", "home")
	reaches(t, machine, inHome, time.Minute)

	packets := sent.Packets()
	others := map[string]int{}
	for _, p := range packets {
		if p.Network != netHome || !p.Outgoing || p.Dst.IsMulticast() && p.Proto == lab.ProtoICMPv6 {
			continue
		}
		if thinkpols := p.Dst == server.IPv4(lab.NetServers) || p.Dst == server.IPv6(lab.NetServers) || p.Proto == lab.ProtoUDP && p.DstPort != leakPort ||
			p.Dst == site && p.Proto == lab.ProtoTCP && p.DstPort == 443; !thinkpols {
			others[fmt.Sprintf("protocol %d to %v port %d", p.Proto, p.Dst, p.DstPort)]++
		}
	}
	if len(others) != 0 || len(packets) == 0 {
		t.Errorf("of %d packets with the kill switch on, others than thinkpol's have left: %v", len(packets), others)
	}

	machine.MustExec(t, "thinkpol", "leave", "-yes")
	waitStatus(t, machine, problem("no_space"))
	has("")
	reaches(t, machine, site, time.Minute)
}
