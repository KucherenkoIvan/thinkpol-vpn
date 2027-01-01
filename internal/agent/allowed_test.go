package agent

import (
	"context"
	"fmt"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/servers"
	"log/slog"
	"net/netip"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// config.json's lists are what the node allows.
func TestTheConfigsListsAreWhatIsAllowed(t *testing.T) {
	for file, want := range map[string]domain.Allowed{
		`{"mode": "tunnel", "transports": {"udp": {}}}`:                                                 {Transports: []string{"udp"}},
		`{"mode": "lan", "transports": {"udp": {}, "reality": {}}}`:                                     {Transports: []string{"reality", "udp"}},
		`{"isolation": "container", "ingress": {}, "transports": {"reality": {}}}`:                      {Transports: []string{"reality"}, Ingress: true},
		`{"isolation": "container", "relay": {}, "transports": {"reality": {}}}`:                        {Transports: []string{"reality"}, Relay: true},
		`{"isolation": "container", "egress": {"private_prefixes": []}, "transports": {"reality": {}}}`: {Transports: []string{"reality"}, Egress: true},
	} {
		cfg := located(configDir(t, []byte(file)))
		if err := ApplySettings(&cfg, nil); err != nil {
			t.Errorf("%s: %v", file, err)
		} else if !reflect.DeepEqual(cfg.Allowed, want) {
			t.Errorf("%s: %+v, want %+v", file, cfg.Allowed, want)
		}
	}
}

// A worker applies its config's switches to the signed map itself: without relay, b's
// packets to c end at a.
func TestAWorkerForwardsOnlyWithRelayAllowed(t *testing.T) {
	s := newTestSpace(t)
	c := NodeKeys{ID: netmap.NodeID{0, 0, 0, 0, 0, 0, 0, 3}, Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	b4, _ := overlay(2)
	c4, c6 := overlay(3)
	peer := func(k NodeKeys, addrs ...netip.Addr) netmap.Peer {
		return netmap.Peer{ID: k.ID, WireGuardKey: k.WireGuard.Public(), Addresses: addrs, Paths: []netmap.Path{{FirstHop: s.a.ID}}}
	}
	relay, secB := s.sections()
	secC := secB
	secC.Node.ID, secC.Node.IPv4, secC.Node.IPv6 = c.ID, c4, c6
	secB.Peers, secC.Peers = []netmap.Peer{peer(c, c4)}, []netmap.Peer{peer(s.b, b4)}
	inC := relay.Inbound[0]
	inC.Peer, inC.Credential = c.ID, []byte("c's link secret in the test space")
	relay.Inbound = append(relay.Inbound, inC)
	secC.Links = []netmap.Link{{Peer: s.a.ID, Endpoints: []netmap.Endpoint{{Transport: memory.Name, Address: s.listen, Credential: inC.Credential}}}}
	relay.Node.Relay, relay.Peers = true, nil
	relay.Routes = []netmap.Route{{Destination: s.b.ID, NextHops: []netmap.NodeID{s.b.ID}}, {Destination: c.ID, NextHops: []netmap.NodeID{c.ID}}}
	env, err := netmap.Build(s.signing, netmap.Contents{SpaceID: s.id, Version: 1, RecoveryKey: s.recovery, Recipients: []netmap.Recipient{
		{Key: s.a.Map.Public(), Section: relay}, {Key: s.b.Map.Public(), Section: secB}, {Key: c.Map.Public(), Section: secC},
	}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := netmap.Verify(env, s.trust())
	if err != nil {
		t.Fatal(err)
	}

	for _, allowed := range []bool{true, false} {
		t.Run(fmt.Sprint("relay=", allowed), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, reg := memoryRegistry(t)
				config := servers.WorkerConfig{Keys: s.a, Trust: s.trust(), Map: env, Allowed: everything}
				config.Allowed.Relay = allowed
				sent, err := config.Encode()
				if err != nil {
					t.Fatal(err)
				}
				if config, err = servers.DecodeWorkerConfig(sent); err != nil {
					t.Fatal(err)
				}
				a := newRunningNode()
				dp := workerDataPlane(a.dataPlane(t, reg, NodeKeys{}, nil), config, slog.New(slog.NewTextHandler(a.log, nil)), worker.NewSeeds(), nil, testWays())
				dp.Member = membershipOf(t, m, config.Keys, true, config.Allowed)
				dp.Inbound = engine.DirectInbound(reg)
				a.run(t, dp)
				startNode(t, reg, c, m)
				b := startNode(t, reg, s.b, m)
				if allowed {
					b.ping(t, b4, c4)
					return
				}
				linked := func() bool {
					ns := neighborsOf(a.status())
					return len(ns) == 2 && ns[0].State == path.Up && ns[1].State == path.Up
				}
				soon(t, linked)
				b.applied(t, 1) // before that its WireGuard has no peer and drops the ping
				b.ch.Load().Outbound <- packettest.Echo(b4, c4, 7, 1, []byte("ping"))
				soon(t, func() bool { return a.status().DataPlane.Path.NoRoute > 0 })
				if n := a.status().DataPlane.Path.Forwarded; n != 0 {
					t.Errorf("forwarded %d packets", n)
				}
			})
		})
	}
}

// startServer runs a's server in dir on a stand-in supervisor, as up does.
func startServer(t *testing.T, s *testSpace, dir string, allowed domain.Allowed) (*Node, *fakeSupervisor, chan<- []byte, func()) {
	t.Helper()
	_, reg := memoryRegistry(t)
	cfg := serverConfig(dir)
	cfg.Allowed = allowed
	n, err := Prepare(cfg, Logs{}, testPlatform())
	if err != nil {
		t.Fatal(err)
	}
	sup, maps, done := &fakeSupervisor{}, make(chan []byte, 1), make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- n.serverSpaces(sup, reg).Run(ctx, maps) }()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	return n, sup, maps, stop
}

// A server whose map asks for a switch and a transport its config.json doesn't list
// serves without them and says so, takes the map's other changes, and is in the
// same state after a restart.
func TestAServerRunsOnlyWhatItsConfigAllows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		asksForMore := func(sec *netmap.Section) {
			sec.Node.Egress = true
			sec.Node.Listeners = append(sec.Node.Listeners, netmap.Listener{Transport: "udp", Address: s.listen})
		}
		dir := s.nodeDir(t, s.a, 1)
		allowed := domain.Allowed{Transports: []string{memory.Name}, Ingress: true}
		check := func(n *Node, sup *fakeSupervisor, version uint64, inbound int) {
			t.Helper()
			soon(t, func() bool {
				st := n.Status()
				return st.MapVersion == version && st.Connection == domain.ConnectionServing
			})
			sp, ls, _ := sup.last()
			if len(sp) != 1 || sp[0].Egress != (supervisor.EgressGrant{}) || len(sp[0].Inbound[memory.Name]) != inbound {
				t.Errorf("version %d: spaces %+v, want no egress and %d inbound links", version, sp, inbound)
			}
			if len(ls) != 1 || ls[0].Transport != memory.Name {
				t.Errorf("version %d: listeners %+v", version, ls)
			}
			if c, err := servers.DecodeWorkerConfig(sp[0].Config); err != nil || !reflect.DeepEqual(c.Allowed, allowed) {
				t.Errorf("version %d: the worker is allowed %+v, %v", version, c.Allowed, err)
			}
			st := n.Status()
			if want := []domain.Rejected{{What: "egress", Why: domain.SwitchNotAllowed}, {What: "udp listener", Why: domain.TransportNotAllowed}}; !slices.Equal(st.Rejected, want) {
				t.Errorf("version %d: rejected %v, want %v", version, st.Rejected, want)
			}
			if h := st.Health(); h.Level != HealthDegraded || !slices.Equal(h.Problems, []Problem{ProblemSwitchNotAllowed, ProblemTransportNotAllowed}) {
				t.Errorf("version %d: health %+v", version, h)
			}
		}

		n, sup, maps, stop := startServer(t, s, dir, allowed)
		soon(t, func() bool { return n.Status().Connection == domain.ConnectionServing })
		if st := n.Status(); len(st.Rejected) != 0 || st.Health().Level != HealthOK {
			t.Fatalf("on a map that asks for nothing more: %+v", st)
		}
		maps <- s.buildEditing(t, 2, s.a, asksForMore)
		check(n, sup, 2, 1)
		revoked := s.buildEditing(t, 3, s.a, func(sec *netmap.Section) { asksForMore(sec); sec.Inbound, sec.Peers = nil, nil })
		maps <- revoked
		soon(t, func() bool { return n.Status().MapVersion == 3 })
		bubble.Pass(blobs.HandWithin) // the device's links pass meanwhile
		check(n, sup, 3, 0)

		stop()
		writeFile(t, located(dir).MapPath(), revoked, 0o600)
		n, sup, _, _ = startServer(t, s, dir, allowed)
		check(n, sup, 3, 0)
	})
}

// A node that runs closed off and whose map turns on LAN and tunnel runs nothing of it and says so, at start
// and while running, until a map turns them off.
func TestANodeClosedOffRunsNothingOfAMapWithLANAndTunnel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		lanAndTunnel := func(a, b *netmap.Section) {
			a.Node.Switches, a.Node.Listeners = netmap.Switches{LAN: true, Tunnel: true}, nil
			a.Inbound, a.Peers, b.Links, b.Peers = nil, nil, nil, nil
		}
		dir := s.nodeDir(t, s.a, 1)
		writeFile(t, located(dir).MapPath(), s.buildBoth(t, 1, lanAndTunnel), 0o600)
		n, sup, maps, _ := startServer(t, s, dir, everything)
		idle := func(version uint64) {
			t.Helper()
			var st Status
			soon(t, func() bool {
				st = n.Status()
				return st.IsolationMismatch && st.MapVersion == version && st.Connection == domain.ConnectionRemoved
			})
			if h := st.Health(); h.Level != HealthDown || !slices.Equal(h.Problems, []Problem{ProblemIsolationMismatch}) {
				t.Errorf("version %d: health %+v", version, h)
			}
			if sp, ls, _ := sup.last(); len(sp)+len(ls) != 0 {
				t.Errorf("version %d: serving %+v on %+v", version, sp, ls)
			}
		}
		idle(1)
		maps <- s.build(t, 2)
		soon(t, func() bool {
			st := n.Status()
			return st.Connection == domain.ConnectionServing && !st.IsolationMismatch
		})
		maps <- s.buildBoth(t, 3, lanAndTunnel)
		idle(3)
	})
}

// A device dials nothing over a transport it doesn't list, and its kill switch
// lets nothing out to it; with no link left it is down, not merely degraded.
func TestADeviceWithNoAllowedTransportHasNoLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true, deviceOpt{prepare: func(c *Config, _ *Platform) { c.Allowed.Transports = []string{"udp"} }})
		st := b.tunnel(t, domain.ConnectionRunning)
		if want := []domain.Rejected{{What: "link to " + s.a.ID.String() + " over " + memory.Name, Why: domain.TransportNotAllowed}}; !slices.Equal(st.Rejected, want) {
			t.Errorf("rejected %v, want %v", st.Rejected, want)
		}
		h := st.Health()
		if len(neighborsOf(st)) != 0 || h.Level != HealthDown || !slices.Contains(h.Problems, ProblemNoLinkUp) || !slices.Contains(h.Problems, ProblemTransportNotAllowed) {
			t.Errorf("health %+v, neighbors %+v", h, neighborsOf(st))
		}
		if e := dataplane.DialedEndpoints(b.node.Member.Section(), reg, false); len(e) != 0 {
			t.Errorf("the kill switch lets out %v", e)
		}
	})
}

// config.json that doesn't allow ingress wins over the map: no listener of it is opened,
// a plugin's included.
func TestAMachineWithoutIngressAllowedOpensNoPort(t *testing.T) {
	_, reg := memoryRegistry(t, program.New("pigeon"))
	at := netip.MustParseAddrPort("192.0.2.9:7000")
	asked := netmap.Section{Node: netmap.NodeSettings{Switches: netmap.Switches{LAN: true, Ingress: true},
		Listeners: []netmap.Listener{{Transport: memory.Name, Address: at}, {Transport: "pigeon", Address: at}}}}
	for ingress, want := range map[bool]int{true: 2, false: 0} {
		s, _ := narrowTo(domain.Allowed{Transports: []string{memory.Name, "pigeon"}, Ingress: ingress}, true)(asked)
		if got := (withIngress{engine.DirectInbound(reg)}).Listeners(s); len(got) != want {
			t.Errorf("ingress allowed %v: %d listeners, want %d", ingress, len(got), want)
		}
	}
}

// Only on Linux has a member's machine a gate and egress: elsewhere the build's own transports
// aren't listened on and no traffic is let out, which the status names, and the rest of the map is run.
func TestAMachineThatIsntLinuxLeavesOutItsListenersAndEgress(t *testing.T) {
	asked := netmap.Section{Node: netmap.NodeSettings{Switches: netmap.Switches{Tunnel: true, Ingress: true, Egress: true},
		Listeners: []netmap.Listener{{Transport: "reality"}, {Transport: "pigeon"}}}, Links: []netmap.Link{{}}}
	allowed := domain.Allowed{Transports: []string{"reality", "pigeon"}, Ingress: true, Egress: true}
	s, left := narrowTo(allowed, false)(asked)
	if len(s.Node.Listeners) != 1 || s.Node.Listeners[0].Transport != "pigeon" || len(s.Links) != 1 || !s.Node.Ingress || s.Node.Egress {
		t.Errorf("it runs %+v", s)
	}
	if want := []domain.Rejected{{What: "egress", Why: domain.LinuxOnly}, {What: "reality listener", Why: domain.LinuxOnly}}; !slices.Equal(left, want) {
		t.Errorf("rejected %v, want %v", left, want)
	}
	if s, left := narrowTo(allowed, true)(asked); len(s.Node.Listeners) != 2 || !s.Node.Egress || left != nil {
		t.Errorf("on Linux it runs %+v, without %v", s, left)
	}
}
