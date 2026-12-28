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
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
)

const (
	downloadPort = 5001
	leakPort     = 5002 // what else the machine sends to, by TCP, UDP and ping
)

// switching is a machine that is to be in home, and then in office.
type switching struct {
	*testing.T
	machine      *lab.Node
	network      string // the machine's
	inet         *lab.Node
	service      *lab.Process
	servers      []*lab.Node
	home, office *m0Space
	via          string // office's node that a link leads to
	// inHome and inOffice are nodes there.
	inHome, inOffice netip.Addr
	// lan: office takes nothing but what is for its nodes, so the kill switch isn't in place
	// there.
	lan bool
}

// moved gives a space the other name and addresses, before it is built.
func moved(spec string) string {
	return strings.NewReplacer("name: home,", "name: office,", "100.64.0.0/10", "100.65.0.0/16").Replace(spec)
}

func TestAMachineSwitchesSpaces(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*testing.T) *switching{"to one with a server": toAServer, "to one of home computers": toHomeComputers} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prepare(t).run()
		})
	}
}

func toAServer(t *testing.T) *switching {
	l := lab.Start(t, lab.Upstream().With(lab.NodeSpec{Name: laptop, Networks: []string{lab.NetDevices}, Gateway: lab.Router}).
		Only(lab.Router, lab.Server1, lab.Server2, lab.Camouflage, lab.Internet, lab.DeviceA, lab.DeviceB, laptop))
	s := &switching{T: t, machine: l.Node(laptop), network: lab.NetDevices, servers: []*lab.Node{l.Node(lab.Server1), l.Node(lab.Server2)}, inet: l.Node(lab.Internet),
		via: lab.Server1, inHome: netip.MustParseAddr("100.64.0.2"), inOffice: netip.MustParseAddr("100.65.0.2")}
	s.home = newHomeOn(t, l, l.Node(lab.DeviceA), s.servers[0], linksettings.UDP)
	s.office = newHomeOn(t, l, l.Node(lab.DeviceB), s.servers[1], linksettings.UDP)
	s.office.builder.WriteFile(t, s.office.spec, []byte(moved(string(fileOf(t, s.office.builder, s.office.spec)))))
	s.home.serve(t, s.servers[0])
	s.office.serve(t, s.servers[1])
	return s
}

// serve has server run the space with its admin's device-a.
func (s *m0Space) serve(t *testing.T, server *lab.Node) {
	t.Helper()
	envelope, _ := s.build(t)
	s.install(t, server, lab.Server1, envelope)
	s.install(t, s.builder, lab.DeviceA, envelope)
	startUp(t, server)
	startUp(t, s.builder)
	waitStatusFor(t, s.builder, 90*time.Second, nil, tunnelRunning, linkUp)
}

func toHomeComputers(t *testing.T) *switching {
	l, _ := threeHomes(t, "p2phome.yaml") // its network
	s := &switching{T: t, machine: l.Node(lab.DeviceB), network: netHome, servers: []*lab.Node{l.Node(lab.Server1)}, inet: l.Node(lab.Internet),
		via: deviceC, inHome: netip.MustParseAddr("100.64.0.2"), inOffice: netip.MustParseAddr("100.65.0.1"), lan: true}
	s.home = newM0Space(t, l.Node(lab.DeviceA), s.servers[0])
	s.home.nameHome(t, "m0.yaml")
	s.servers[0].MustExec(t, "ip", "route", "add", "default", "via", s.inet.IPv4(lab.NetServers).String()) // its way out
	s.home.serve(t, s.servers[0])
	home := l.Node(deviceC)
	s.office = &m0Space{builder: home, spec: "/tmp/m0/spec.yaml"}
	s.office.install(t, home, deviceC, s.office.buildHomes(t, s.inet.IPv4(lab.NetServers).String(), moved(homesSpec)))
	configure(t, home, `{"mode": "lan", "ingress": {}}`)
	startUp(t, home)
	return s
}

// run: the machine is in home with the kill switch on, and downloads something through it. It
// accepts a link to office, is killed while it waits for the approval and once more in the
// middle of a switch, goes back and leaves each of the two. All that while other programs on
// it try to send, by the route table and past it, and nothing of theirs leaves.
func (s *switching) run() {
	site := s.inet.IPv4(lab.NetServers)
	// Private addresses go direct, so the site has another one.
	s.inet.MustExec(s, "ip", "addr", "add", foreignA+"/24", "dev", s.inet.Interface(lab.NetServers))
	for i, n := range s.servers {
		n.MustExec(s, "ip", "addr", "add", fmt.Sprintf("203.0.113.%d/24", 3+i), "dev", n.Interface(lab.NetServers))
	}
	s.inet.Start(s, "socat", fmt.Sprintf("TCP-LISTEN:%d,reuseaddr,fork", downloadPort), "SYSTEM:while head -c 20000 /dev/zero; do sleep 0.1; done")
	for _, how := range []string{"TCP-LISTEN", "UDP-RECVFROM"} {
		s.inet.Start(s, "socat", fmt.Sprintf("%s:%d,reuseaddr,fork", how, leakPort), "SYSTEM:echo here")
	}
	waitListeners(s.T, s.inet, downloadPort, 1)

	s.service = startUp(s.T, s.machine)
	waitStatus(s.T, s.machine, problem("no_space"))
	window := s.machine.Start(s, "thinkpol", "join", s.home.newLink(s.T, "ann", lab.Server1))
	s.approve(s.home, shownCode(s.T, window))
	ends(s.T, window, true, "Joined.")
	reaches(s.T, s.machine, s.inHome, 3*time.Minute)

	sent := s.machine.Capture(s, "")
	s.othersSend(foreignA)
	s.othersSend(site.String())
	download := s.machine.Start(s, "sh", "-c", fmt.Sprintf("exec socat -u TCP:%s:%d,keepalive,keepidle=2,keepintvl=2,keepcnt=5 - >/dev/null", foreignA, downloadPort))
	s.inet.Capture(s, fmt.Sprintf("tcp src port %d and len > 1000", downloadPort)).WaitFor(s, time.Minute, func(lab.Packet) bool { return true })

	join := []string{"thinkpol", "join", s.office.newLink(s.T, "ann", s.via)}
	if s.lan {
		join = append(join, "-tunnel=false")
	}
	window = s.machine.Start(s, join...)
	code := shownCode(s.T, window)
	select {
	case <-download.Done():
	case <-time.After(time.Minute):
		s.Error("the download goes on without its space")
	}
	s.has("", "home")
	s.kill()
	if again := shownCode(s.T, s.machine.Start(s, "thinkpol", "join")); again != code {
		s.Fatalf("another code after a crash: %s, was %s", again, code)
	}
	var inOffice [2][2]time.Time
	inOffice[0][0] = time.Now()
	s.approve(s.office, code)
	reaches(s.T, s.machine, s.inOffice, homesMeet)
	s.has("office", "home", "office")
	unreached(s.T, s.machine, s.inHome, 10) // it was up until the switch
	if s.lan {
		reaches(s.T, s.machine, site, time.Minute)
	}

	s.machine.MustExec(s, "thinkpol", "space", "home")
	inOffice[0][1] = time.Now()
	reaches(s.T, s.machine, s.inHome, time.Minute)
	unreached(s.T, s.machine, s.inOffice, 45) // longer than a neighbor takes to be found
	inOffice[1][0] = time.Now()
	s.machine.Start(s, "thinkpol", "space", "office")
	s.kill()
	s.machine.MustExec(s, "thinkpol", "space", "office")
	reaches(s.T, s.machine, s.inOffice, homesMeet)
	s.machine.MustExec(s, "thinkpol", "space", "home")
	inOffice[1][1] = time.Now()
	s.machine.MustExec(s, "thinkpol", "leave", "-yes", "office")
	s.has("home", "home")
	reaches(s.T, s.machine, s.inHome, time.Minute)
	s.onlyThinkpols(sent.Packets(), inOffice, netip.MustParseAddr(foreignA), site)

	s.machine.MustExec(s, "thinkpol", "leave", "-yes")
	waitStatus(s.T, s.machine, problem("no_space"))
	s.has("")
	reaches(s.T, s.machine, site, time.Minute)
}

func (s *switching) approve(space *m0Space, code string) {
	s.Helper()
	space.asks(s.T, code)
	space.mustTpolAdmin(s.T, append([]string{"link", "approve", "ann", "-name", "anns-laptop"}, strings.Fields(code)...)...)
}

func (s *switching) othersSend(to string) {
	for _, send := range []string{
		"ping -n -i 0.2 %[1]s", "ping -n -i 0.2 -I %[2]s %[1]s",
		"while :; do nc -z -w 1 %[1]s %[3]d; echo x | socat -t 0.1 - UDP:%[1]s:%[3]d; curl -s -m 1 --interface %[2]s http://%[1]s:%[3]d; sleep 0.2; done",
	} {
		s.machine.Start(s, "sh", "-c", fmt.Sprintf("("+send+") >/dev/null 2>&1", to, s.machine.Interface(s.network), leakPort))
	}
}

// kill is a crash, and the service manager's restart.
func (s *switching) kill() {
	s.Helper()
	s.machine.MustExec(s, "pkill", "-9", "-f", "thinkpol up")
	<-s.service.Done()
	s.service = startUp(s.T, s.machine)
	waitStatus(s.T, s.machine)
}

// has waits for the list of the machine's spaces to be names, with that active one.
func (s *switching) has(active string, names ...string) {
	s.Helper()
	lab.Eventually(s, time.Minute, func() error {
		out, err := execRead(s.machine, execTimeout, "thinkpol", "spaces")
		var got []string
		for line := range strings.Lines(out) {
			f := strings.Fields(line)
			if got = append(got, f[0]); (f[len(f)-1] == "active") != (f[0] == active) {
				return fmt.Errorf("%q isn't the active one alone:\n%s", active, out)
			}
		}
		if slices.Sort(got); err != nil || !slices.Equal(got, names) {
			return fmt.Errorf("the spaces are %v (%w)", got, err)
		}
		return nil
	})
}

// onlyThinkpols checks what left the machine, but for the times in office where the kill
// switch isn't for that space.
func (s *switching) onlyThinkpols(sent []lab.Packet, inOffice [2][2]time.Time, sites ...netip.Addr) {
	s.Helper()
	others, seen := map[string]int{}, 0
	for _, p := range sent {
		in := slices.ContainsFunc(inOffice[:], func(w [2]time.Time) bool { return p.Time.After(w[0]) && p.Time.Before(w[1]) })
		if p.Network != s.network || !p.Outgoing || s.lan && in || p.Dst.IsMulticast() && p.Proto == lab.ProtoICMPv6 {
			continue
		}
		seen++
		if p.Proto == lab.ProtoICMP && !slices.Contains(sites, p.Dst) {
			continue // the kernel's answer when the server's packets meet a closed port
		}
		if links := p.Proto == lab.ProtoUDP && p.DstPort != leakPort && p.DstPort != 53; !links && (p.Proto != lab.ProtoTCP || p.DstPort != 443) {
			others[fmt.Sprintf("protocol %d to %v port %d", p.Proto, p.Dst, p.DstPort)]++
		}
	}
	s.Logf("%d packets left with the kill switch on", seen)
	if len(others) != 0 || seen == 0 {
		s.Errorf("others than thinkpol's: %v", others)
	}
}
