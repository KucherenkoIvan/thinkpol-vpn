//go:build lab

package lab_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const (
	laptop = "laptop"
	phone  = "phone"
)

// joinerTopology has two machines more than the space.
var joinerTopology = lab.Upstream().With(
	lab.NodeSpec{Name: laptop, Networks: []string{lab.NetDevices}, Gateway: lab.Router},
	lab.NodeSpec{Name: phone, Networks: []string{lab.NetDevices}, Gateway: lab.Router},
).Only(lab.Router, lab.Server1, lab.Camouflage, lab.DeviceA, lab.DeviceB, laptop, phone)

// newHome is the space "home", with server-1, its exit, device-a and device-b: its
// folder is on device-a, the admin's.
func newHome(t *testing.T, l *lab.Lab, transport string) *m0Space {
	t.Helper()
	return newHomeOn(t, l, l.Node(lab.DeviceA), l.Node(lab.Server1), transport)
}

// newHomeOn has admin for its device-a and server for its server-1.
func newHomeOn(t *testing.T, l *lab.Lab, admin, server *lab.Node, transport string) *m0Space {
	t.Helper()
	s := newM0Space(t, admin, server)
	s.env = append(s.env, "CAMOUFLAGE_IPV4="+lab.StartCamouflage(t, l)[0].Addr().String())
	s.nameHome(t, map[string]string{linksettings.Reality: "reality.yaml", linksettings.UDP: "m0.yaml"}[transport])
	return s
}

// nameHome has the space made by lab/maps/<spec>, named, and with an exit: a machine asks for
// the tunnel unless told otherwise.
func (s *m0Space) nameHome(t *testing.T, spec string) {
	t.Helper()
	s.spec = "/tmp/m0/spec.yaml"
	s.builder.MustExec(t, "sh", "-ec", `{
		sed 's/^space: {/&name: home, /; s/^    relay: true$/&\n    egress: true/' /src/lab/maps/`+spec+`
		printf 'rules:\n  - default -> chain:out\nchains:\n  - name: out\n    exit_node: server-1\n'
	} >`+s.spec)
}

// tpolAdmin runs the admin's program in the space's folder, and returns what it says.
func (s *m0Space) tpolAdmin(t *testing.T, args ...string) (lab.Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return s.builder.Exec(ctx, append([]string{"sh", "-ec", `cd /tmp/m0 && exec tpol-admin "$@"`, "tpol-admin"}, args...)...)
}

func (s *m0Space) mustTpolAdmin(t *testing.T, args ...string) lab.Result {
	t.Helper()
	res, err := s.tpolAdmin(t, args...)
	if err != nil {
		t.Fatalf("tpol-admin %v: %v\n%s", args[:2], err, res.Stderr)
	}
	return res
}

// newLink is what the admin sends to one machine's owner.
func (s *m0Space) newLink(t *testing.T, name, via string) string {
	t.Helper()
	return strings.TrimSpace(s.mustTpolAdmin(t, "link", "new", name, "-via", via).Stdout)
}

// asks waits until the admin sees a machine that shows code.
func (s *m0Space) asks(t *testing.T, code string) string {
	t.Helper()
	var list string
	lab.Eventually(t, 90*time.Second, func() error {
		res, err := s.tpolAdmin(t, "link", "list")
		if list = res.Stdout; err != nil || !strings.Contains(list, code) {
			return fmt.Errorf("no machine asks with the join code %s: %w\n%s%s", code, err, list, res.Stderr)
		}
		return nil
	})
	return list
}

var joinCode = regexp.MustCompile(`\b\d{3} \d{3}\b`)

// shownCode is what the person at the machine reads out. Two homes take a while to meet.
func shownCode(t *testing.T, p *lab.Process) string {
	t.Helper()
	var code string
	lab.Eventually(t, 3*time.Minute, func() error {
		if code = joinCode.FindString(p.Output()); code == "" {
			return fmt.Errorf("no join code in %q", p.Output())
		}
		return nil
	})
	return code
}

// ends waits for a join command to say how the joining ended.
func ends(t *testing.T, p *lab.Process, joined bool, says string) {
	t.Helper()
	select {
	case <-p.Done():
	case <-time.After(3 * time.Minute):
		t.Fatalf("not over after 3 minutes:\n%s", p.Output())
	}
	if err := p.Err(); (err == nil) != joined || !strings.Contains(p.Output(), says) {
		t.Fatalf("%v, want %q:\n%s", err, says, p.Output())
	}
}

// TestAMachineJoinsByALink: nobody copies a file. The admin's tpol-admin makes a
// link, a machine that has thinkpol and nothing else opens it and shows a code, and
// once the admin has approved that code it reaches another machine by its name, and is
// reached by its own. The links have the lab's delay and loss. Over reality the service
// and the server restart while the machine waits, and it is off when it is approved. The
// next machine is declined, and says so.
func TestAMachineJoinsByALink(t *testing.T) {
	t.Parallel()
	for transport, restarts := range map[string]bool{linksettings.UDP: false, linksettings.Reality: true} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			l := lab.Start(t, joinerTopology)
			space, machine, server, friend := newHome(t, l, transport), l.Node(laptop), l.Node(lab.Server1), l.Node(lab.DeviceB)
			envelope, _ := space.build(t)
			for _, name := range []string{lab.Server1, lab.DeviceA, lab.DeviceB} {
				space.install(t, l.Node(name), name, envelope)
			}
			serving := startUp(t, server)
			for _, name := range []string{lab.DeviceA, lab.DeviceB} {
				startUp(t, l.Node(name))
				waitStatusFor(t, l.Node(name), 90*time.Second, nil, tunnelRunning, linkUp)
			}
			service := startUp(t, machine)
			waitStatus(t, machine, problem("no_space"))

			link := space.newLink(t, "ann", lab.Server1)
			window := machine.Start(t, "thinkpol", "join", link, "-name", "anns-laptop")
			code := shownCode(t, window)
			sent := machine.MustExec(t, "thinkpol", "report")
			t.Logf("the report of a machine that waits:\n%s", sent)
			if !strings.Contains(sent, "state: waiting") || strings.Contains(sent, code) || strings.Contains(sent, link[len(link)/2:]) {
				t.Error("the report doesn't say that it waits, or quotes the link or the code")
			}
			if list, host := space.asks(t, code), strings.TrimSpace(machine.MustExec(t, "hostname")); !strings.Contains(list, host+", linux/") || !strings.Contains(list, `"anns-laptop"`) {
				t.Errorf("the admin reads\n%s", list)
			}
			if restarts {
				_ = service.Stop()
				ends(t, window, false, "stopped")
				service = startUp(t, machine)
				waitStatus(t, machine, problem("joining"))
				if again := shownCode(t, machine.Start(t, "thinkpol", "join")); again != code {
					t.Fatalf("another code after the service's restart: %s, was %s", again, code)
				}
				_ = serving.Stop() // it forgets who waits
				serving = startUp(t, server)
				space.asks(t, code)
				_ = service.Stop()
			}
			approved := space.mustTpolAdmin(t, append([]string{"link", "approve", "ann", "-name", "anns-laptop"}, strings.Fields(code)...)...)
			version := regexp.MustCompile(`map version (\d+)`).FindStringSubmatch(approved.Stderr)
			if version == nil {
				t.Fatalf("approving said %q", approved.Stderr)
			}
			next := l.Node(phone)
			if restarts {
				_ = serving.Stop()
				startUp(t, server)
				late := startRole(t, next, "machine", link)
				said(t, late, 1, `^answer: used$`)
				_ = late.Stop()
				service = startUp(t, machine)
			} else {
				ends(t, window, true, "Joined.")
			}
			waitStatusFor(t, machine, 3*time.Minute, nil, tunnelRunning, mapApplied(version[1]), linkUp)
			theirs, _ := space.overlay(3)
			own, _ := space.overlay(4) // the next free one
			mustResolve(t, machine, "device-b.home.tpol.internal", false, theirs.String())
			ping(t, machine, theirs)
			waitStatus(t, friend, mapApplied(version[1]))
			mustResolve(t, friend, "anns-laptop.home.tpol.internal", false, own.String())
			ping(t, friend, own)
			if out := machine.MustExec(t, "ls", dataDir); strings.Contains(out, "join.json") {
				t.Errorf("the link is still on disk: %s", out)
			}
			if res, err := cli(t, machine, []string{"thinkpol", "join", link}); err == nil || !strings.Contains(res.Stderr, "already_in_space") {
				t.Errorf("a machine in a space joins another: %v\n%s", err, res.Stderr)
			}
			ends(t, machine.Start(t, "thinkpol", "join"), true, "Joined.")
			_ = service.Stop()
			startUp(t, machine)
			waitStatus(t, machine, mapApplied(version[1]), linkUp)

			getsNoAnswer(t, next, link)
			ping(t, friend, own)
			startUp(t, next)
			waitStatus(t, next, problem("no_space"))
			window = next.Start(t, "thinkpol", "join", space.newLink(t, "bob", lab.Server1))
			space.asks(t, shownCode(t, window))
			space.mustTpolAdmin(t, "link", "decline", "bob")
			ends(t, window, false, "Declined.")
			waitStatus(t, next, problem("no_space"))
		})
	}
}

// getsNoAnswer waits until a copy of link opened at n is told nothing, for longer than an
// answer takes.
func getsNoAnswer(t *testing.T, n *lab.Node, link string) {
	t.Helper()
	lab.Eventually(t, 3*time.Minute, func() error {
		copied := startRole(t, n, "machine", link)
		select {
		case <-copied.Done():
		case <-time.After(30 * time.Second):
		}
		_ = copied.Stop()
		if out := copied.Output(); strings.Contains(out, "answer:") {
			return fmt.Errorf("the place still answers:\n%s", out)
		}
		return nil
	})
}

// TestALinkThatFailsSaysWhy: a link that expires while the machine waits, and one that
// another machine used first. tpol-admin's links live for 7 days, so these are the
// test's own.
func TestALinkThatFailsSaysWhy(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, joinerTopology)
	space, server := newHome(t, l, linksettings.Reality), l.Node(lab.Server1)
	maps := newJoinSpace(t, space, lab.Server1, lab.DeviceA)
	endpoints := maps.recipients[1].Section.Links[0].Endpoints
	endpoint := endpoints[slices.IndexFunc(endpoints, func(e netmap.Endpoint) bool { return e.Address.Addr().Is4() })]
	newLink := func(life time.Duration) string {
		_, link := maps.place(endpoint, netmap.GenerateNodeKey().Public(), time.Now().Add(life))
		text, err := link.Encode()
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	short, used := newLink(150*time.Second), newLink(time.Hour)
	space.install(t, server, lab.Server1, maps.build(t))
	first, second := l.Node(laptop), l.Node(phone)
	for _, n := range []*lab.Node{first, second} {
		startUp(t, n)
		waitStatus(t, n, problem("no_space"))
	}
	early := first.Start(t, "thinkpol", "join", used)
	lab.Eventually(t, time.Minute, func() error {
		sent := strings.TrimSpace(first.MustExec(t, "thinkpol", "report", "-save"))
		text := first.MustExec(t, "cat", sent)
		if !strings.Contains(text, "the last try failed: unreachable, at 20") {
			return fmt.Errorf("no failed try in\n%s", text)
		}
		t.Logf("the report of a machine that reaches nobody, at %s:\n%s", sent, text)
		if strings.Contains(text, used[len(used)/2:]) {
			t.Error("it quotes the link")
		}
		return nil
	})
	startUp(t, server)
	expiring := second.Start(t, "thinkpol", "join", short)
	shownCode(t, expiring)
	shownCode(t, early)
	ends(t, expiring, false, "expired")
	ends(t, second.Start(t, "thinkpol", "join", used), false, "already used")
	waitStatus(t, second, problem("no_space"))
}

// TestAMachineLeavesItsSpace: a machine that joined by a link leaves while no server
// answers, with the kill switch on. The internet works, nothing of the space is on its disk,
// and the same process joins a second space by a link.
func TestAMachineLeavesItsSpace(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, lab.Upstream().With(lab.NodeSpec{Name: laptop, Networks: []string{lab.NetDevices}, Gateway: lab.Router}).
		Only(lab.Router, lab.Server1, lab.Server2, lab.Camouflage, lab.Internet, lab.DeviceA, lab.DeviceB, laptop))
	machine := l.Node(laptop)
	joins := func(admin, server *lab.Node) (space *m0Space, serving *lab.Process) {
		t.Helper()
		space = newHomeOn(t, l, admin, server, linksettings.UDP)
		envelope, _ := space.build(t)
		space.install(t, server, lab.Server1, envelope)
		space.install(t, admin, lab.DeviceA, envelope)
		serving = startUp(t, server)
		startUp(t, admin)
		waitStatusFor(t, admin, 90*time.Second, nil, tunnelRunning, linkUp)
		window := machine.Start(t, "thinkpol", "join", space.newLink(t, "ann", lab.Server1))
		code := shownCode(t, window)
		space.asks(t, code)
		space.mustTpolAdmin(t, append([]string{"link", "approve", "ann", "-name", "anns-laptop"}, strings.Fields(code)...)...)
		ends(t, window, true, "Joined.")
		waitStatusFor(t, machine, 3*time.Minute, nil, tunnelRunning, linkUp)
		theirs, _ := space.overlay(2)
		ping(t, machine, theirs)
		return space, serving
	}
	resolvConf := machine.MustExec(t, "cat", "/etc/resolv.conf")
	service := startUp(t, machine)
	waitStatus(t, machine, problem("no_space"))
	space, serving := joins(l.Node(lab.DeviceA), l.Node(lab.Server1))
	if tables := machine.MustExec(t, "nft", "list", "tables"); !strings.Contains(tables, "thinkpol") {
		t.Fatalf("no kill switch to leave with:\n%s", tables)
	}
	_ = serving.Stop()
	list := []byte("example.net\n")
	id := regexp.MustCompile(`[0-9a-f]{32}`).FindString(string(space.file(t, "keys/space.pub")))
	writePrivate(t, machine, fmt.Sprintf("%s/%s/%x", blobDir, id, sha256.Sum256(list)), list)

	machine.MustExec(t, "thinkpol", "leave", "-yes")
	machine.MustExec(t, "ping", "-c", "3", "-W", "2", l.Node(lab.Internet).IPv4(lab.NetServers).String())
	if tables := machine.MustExec(t, "nft", "list", "tables"); strings.Contains(tables, "thinkpol") {
		t.Errorf("firewall tables left:\n%s", tables)
	}
	if err := wantTUNGone(machine, execTimeout); err != nil {
		t.Error(err)
	}
	if v4, v6, err := routeTableRoutes(machine, execTimeout); err != nil || strings.TrimSpace(v4+v6) != "" {
		t.Errorf("routes left (%v):\n%s%s", err, v4, v6)
	}
	if conf := machine.MustExec(t, "cat", "/etc/resolv.conf"); conf != resolvConf {
		t.Errorf("resolv.conf not restored:\n%s", conf)
	}
	waitStatus(t, machine, problem("no_space"))
	if files := machine.MustExec(t, "find", dataDir, path.Dir(blobDir), "-mindepth", "1"); files != "" {
		t.Errorf("left on the disk:\n%s", files)
	}
	if res, _ := execResult(machine, execTimeout, "grep", "-rlF", "-e", id, "/etc", "/var", "/root", "/run"); id == "" || res.Stdout != "" {
		t.Errorf("the space %q is named in %s", id, res.Stdout)
	}

	joins(l.Node(lab.DeviceB), l.Node(lab.Server2))
	select {
	case <-service.Done():
		t.Errorf("the service ended: %v", service.Err())
	default:
	}
}
