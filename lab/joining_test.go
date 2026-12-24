//go:build lab

package lab_test

import (
	"encoding/base64"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/join"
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

// joinLab is a running space: server-1, device-a, the admin's, and device-b, whose
// overlay names are theirs in the space "home".
type joinLab struct {
	*joinSpace
	l        *lab.Lab
	key      netmap.NodePrivateKey // the admin app's
	endpoint netmap.Endpoint
	links    []join.Link
	places   []netmap.NodeID
	v4, v6   netip.Addr // of the machine that joins
	friend   netip.Addr // device-b's
	server   *lab.Process
	watch    *lab.Process
}

// startJoinLab starts a space with a link for each of lives.
func startJoinLab(t *testing.T, transport string, lives ...time.Duration) *joinLab {
	t.Helper()
	l := lab.Start(t, joinerTopology)
	server := l.Node(lab.Server1)
	space := newM0Space(t, l.Node(lab.Router), server)
	space.spec = map[string]string{linksettings.Reality: "/src/lab/maps/reality.yaml", linksettings.UDP: "/src/lab/maps/m0.yaml"}[transport]
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+lab.StartCamouflage(t, l)[0].Addr().String())
	names := []string{lab.Server1, lab.DeviceA, lab.DeviceB}
	j := &joinLab{joinSpace: newJoinSpace(t, space, names...), l: l, key: netmap.GenerateNodeKey()}
	j.v4, j.v6 = space.overlay(9)
	named := map[netmap.NodeID]string{}
	for i, name := range names {
		named[j.recipients[i].Section.Node.ID] = name
	}
	for _, r := range j.recipients[1:] {
		for i := range r.Section.Peers {
			r.Section.Peers[i].Name = named[r.Section.Peers[i].ID]
		}
	}
	for i := range j.recipients[1:] {
		s := &j.recipients[1+i].Section
		s.SpaceName, s.Node.Name = "home", names[1+i]
	}
	j.friend = j.recipients[2].Section.Node.IPv4
	endpoints := j.recipients[1].Section.Links[0].Endpoints
	j.endpoint = endpoints[slices.IndexFunc(endpoints, func(e netmap.Endpoint) bool { return e.Address.Addr().Is4() })]
	for _, life := range lives {
		place, link := j.place(j.endpoint, j.key.Public(), time.Now().Add(life))
		j.places, j.links = append(j.places, place), append(j.links, link)
	}
	envelope := j.build(t)
	for _, name := range names {
		space.install(t, l.Node(name), name, envelope)
	}
	j.server = startUp(t, server)
	for _, name := range names[1:] {
		startUp(t, l.Node(name))
		waitStatusFor(t, l.Node(name), 90*time.Second, nil, tunnelRunning, linkUp)
	}
	j.watch = startRole(t, l.Node(lab.DeviceA), "watch", j.recipients[0].Section.Node.ID.String())
	return j
}

func (j *joinLab) text(t *testing.T, i int) string {
	t.Helper()
	text, err := j.links[i].Encode()
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// request is what the admin's device hears waits at a link's place.
func (j *joinLab) request(t *testing.T, i int) join.Request {
	t.Helper()
	sealed, err := base64.StdEncoding.DecodeString(said(t, j.watch, 1, ` waiting \[.*\b`+j.places[i].String()+`=([^ \]]+)`)[1])
	if err != nil {
		t.Fatal(err)
	}
	r, err := join.OpenRequest(j.key, sealed)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// publish hands the next map in at the admin's device, from where it spreads.
func (j *joinLab) publish(t *testing.T) {
	t.Helper()
	admin := j.l.Node(lab.DeviceA)
	admin.WriteFile(t, "/tmp/next.bin", j.build(t))
	if err := startRole(t, admin, "hand-in", "/tmp/next.bin").Err(); err != nil {
		t.Fatal(err)
	}
}

// admit makes r's machine a device like device-a, that reaches device-b.
func (j *joinLab) admit(t *testing.T, r join.Request) {
	t.Helper()
	j.approve(r, j.v4, j.v6)
	server, b := &j.recipients[0].Section, &j.recipients[2].Section
	in := server.Inbound[len(server.Inbound)-1]
	server.Routes = append(server.Routes, netmap.Route{Destination: in.Peer, NextHops: []netmap.NodeID{in.Peer}})
	b.Peers = append(b.Peers, netmap.Peer{ID: in.Peer, WireGuardKey: r.WireGuardKey, Name: r.Name,
		Addresses: []netip.Addr{j.v4, j.v6}, Paths: []netmap.Path{{FirstHop: server.Node.ID}}})
	s := j.recipients[1].Section
	s.Node.ID, s.Node.IPv4, s.Node.IPv6, s.Node.Name = in.Peer, j.v4, j.v6, r.Name
	own := j.endpoint
	own.Credential = in.Credential
	s.Links = []netmap.Link{{Peer: server.Node.ID, Endpoints: []netmap.Endpoint{own}}}
	j.recipients = append(j.recipients, netmap.Recipient{Key: r.MapKey, Section: s})
	j.publish(t)
}

var joinCode = regexp.MustCompile(`\b\d{3} \d{3}\b`)

// shownCode is what the person at the machine reads out.
func shownCode(t *testing.T, p *lab.Process) string {
	t.Helper()
	var code string
	lab.Eventually(t, time.Minute, func() error {
		if code = joinCode.FindString(p.Output()); code == "" {
			return fmt.Errorf("no code in %q", p.Output())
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

// TestAMachineJoinsByALink: a machine that has thinkpol and nothing else opens a
// link, shows the code the admin sees, and once approved reaches another machine by
// its name, and is reached by its own. The links have the lab's delay and loss. Over
// reality the service, the server and then both restart while it waits, and the
// approval finds both down.
func TestAMachineJoinsByALink(t *testing.T) {
	t.Parallel()
	for transport, restarts := range map[string]bool{linksettings.UDP: false, linksettings.Reality: true} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			j := startJoinLab(t, transport, 7*24*time.Hour)
			machine, server := j.l.Node(laptop), j.l.Node(lab.Server1)
			service := startUp(t, machine)
			waitStatus(t, machine, problem("no_space"))

			window := machine.Start(t, "thinkpol", "join", j.text(t, 0), "-name", "anns-laptop")
			code := shownCode(t, window)
			r := j.request(t, 0)
			if want := join.Code(j.links[0].Space, j.links[0].Server.Credential, r.WireGuardKey, r.MapKey); code != want {
				t.Fatalf("the machine shows %s, the admin sees %s", code, want)
			}
			if host := strings.TrimSpace(machine.MustExec(t, "hostname")); !r.Overlay || !r.Tunnel || r.Name != "anns-laptop" || r.Host != host || !strings.HasPrefix(r.System, "linux/") {
				t.Errorf("it asked for %+v", r)
			}
			if restarts {
				_ = service.Stop()
				ends(t, window, false, "stopped")
				service = startUp(t, machine)
				waitStatus(t, machine, problem("joining"))
				window = machine.Start(t, "thinkpol", "join")
				if again := shownCode(t, window); again != code {
					t.Fatalf("another code after the service's restart: %s, was %s", again, code)
				}
				_ = j.server.Stop()
				j.server = startUp(t, server)
				_, _ = service.Stop(), j.server.Stop()
				j.admit(t, r)
				j.server, service = startUp(t, server), startUp(t, machine)
			} else {
				j.admit(t, r)
				ends(t, window, true, "Joined.")
			}
			waitStatusFor(t, machine, 3*time.Minute, nil, tunnelRunning, mapApplied(j.version()), linkUp)
			friend := j.l.Node(lab.DeviceB)
			mustResolve(t, machine, "device-b.home.tpol.internal", false, j.friend.String())
			ping(t, machine, j.friend)
			waitStatus(t, friend, mapApplied(j.version()))
			mustResolve(t, friend, "anns-laptop.home.tpol.internal", false, j.v4.String())
			ping(t, friend, j.v4)
			if out := machine.MustExec(t, "ls", dataDir); strings.Contains(out, "join.json") {
				t.Errorf("the link is still on disk: %s", out)
			}
			if res, err := cli(t, machine, []string{"thinkpol", "join", j.text(t, 0)}); err == nil || !strings.Contains(res.Stderr, "already_in_space") {
				t.Errorf("a machine in a space joins another: %v\n%s", err, res.Stderr)
			}
			_ = service.Stop()
			startUp(t, machine)
			waitStatus(t, machine, mapApplied(j.version()), linkUp)
		})
	}
}

// TestALinkThatFailsSaysWhy: a link that was declined, one that expires while the
// machine waits, and one that another machine used first each say so, and leave the
// machine free to open the next one.
func TestALinkThatFailsSaysWhy(t *testing.T) {
	t.Parallel()
	const declined, short, used = 0, 1, 2
	j := startJoinLab(t, linksettings.Reality, time.Hour, 90*time.Second, time.Hour)
	first, second := j.l.Node(laptop), j.l.Node(phone)
	for _, n := range []*lab.Node{first, second} {
		startUp(t, n)
		waitStatus(t, n, problem("no_space"))
	}
	open := func(n *lab.Node, i int) *lab.Process { return n.Start(t, "thinkpol", "join", j.text(t, i)) }

	window, expiring := open(first, declined), open(second, short)
	shownCode(t, window)
	shownCode(t, expiring)
	j.recipients[0].Section.Places[declined].Declined = true
	j.publish(t)
	ends(t, window, false, "Not accepted.")

	shownCode(t, open(first, used))
	ends(t, expiring, false, "expired")
	ends(t, open(second, used), false, "already used")
	waitStatus(t, second, problem("no_space"))
}
