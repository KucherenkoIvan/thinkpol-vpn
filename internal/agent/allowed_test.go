package agent

import (
	"context"
	"fmt"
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
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Each transport and switch config.json doesn't list goes, named, and nothing else
// of the section does.
func TestASectionIsNarrowedToWhatTheConfigAllows(t *testing.T) {
	named, unnamed := netmap.NodeID{1}, netmap.NodeID{2}
	udp, reality := netmap.Endpoint{Transport: "udp", LinkMTU: 1}, netmap.Endpoint{Transport: "reality", LinkMTU: 2}
	asked := func() netmap.Section {
		return netmap.Section{
			Node: netmap.NodeSettings{Switches: netmap.Switches{Ingress: true, Relay: true, Egress: true},
				// Two of udp's, as on a dual-stack server.
				Listeners: []netmap.Listener{{Transport: "udp", Settings: []byte{4}}, {Transport: "reality"}, {Transport: "udp", Settings: []byte{6}}}},
			Peers: []netmap.Peer{{ID: named, Name: "relay-1"}, {ID: unnamed}},
			Links: []netmap.Link{
				{Peer: named, Endpoints: []netmap.Endpoint{udp, reality}},
				{Peer: unnamed, Endpoints: []netmap.Endpoint{udp}},
			},
			Inbound: []netmap.InboundLink{{Peer: named, Transport: "udp"}, {Peer: unnamed, Transport: "p2p"}},
			Routes:  []netmap.Route{{Destination: unnamed, NextHops: []netmap.NodeID{named}}},
			Chains:  []netmap.Chain{{Name: "out"}},
		}
	}
	all := func() Allowed {
		return Allowed{Transports: []string{"p2p", "reality", "udp"}, Ingress: true, Relay: true, Egress: true}
	}
	for _, tc := range []struct {
		name  string
		allow func(*Allowed)
		want  func(*netmap.Section)
		left  []Rejected
	}{
		{"everything", func(*Allowed) {}, func(*netmap.Section) {}, nil},
		{"no ingress", func(a *Allowed) { a.Ingress = false }, func(s *netmap.Section) { s.Node.Ingress = false },
			[]Rejected{{What: "ingress", Why: domain.SwitchNotAllowed}}},
		{"no relay", func(a *Allowed) { a.Relay = false }, func(s *netmap.Section) { s.Node.Relay, s.Routes = false, nil },
			[]Rejected{{What: "relay", Why: domain.SwitchNotAllowed}}},
		{"no egress", func(a *Allowed) { a.Egress = false }, func(s *netmap.Section) { s.Node.Egress = false },
			[]Rejected{{What: "egress", Why: domain.SwitchNotAllowed}}},
		{"no udp", func(a *Allowed) { a.Transports = []string{"p2p", "reality"} }, func(s *netmap.Section) {
			s.Links[0].Endpoints, s.Links[1].Endpoints = []netmap.Endpoint{reality}, []netmap.Endpoint{}
			s.Node.Listeners = s.Node.Listeners[1:2]
		}, []Rejected{{What: "link to relay-1 over udp", Why: domain.TransportNotAllowed}, {What: "link to " + unnamed.String() + " over udp", Why: domain.TransportNotAllowed},
			{What: "udp listener", Why: domain.TransportNotAllowed}}},
		{"no reality", func(a *Allowed) { a.Transports = []string{"p2p", "udp"} }, func(s *netmap.Section) {
			s.Links[0].Endpoints = []netmap.Endpoint{udp}
			s.Node.Listeners = []netmap.Listener{s.Node.Listeners[0], s.Node.Listeners[2]}
		}, []Rejected{{What: "link to relay-1 over reality", Why: domain.TransportNotAllowed}, {What: "reality listener", Why: domain.TransportNotAllowed}}},
		{"no p2p", func(a *Allowed) { a.Transports = []string{"reality", "udp"} }, func(s *netmap.Section) { s.Inbound = s.Inbound[:1] },
			[]Rejected{{What: "links in over p2p", Why: domain.TransportNotAllowed}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			allowed, given, want := all(), asked(), asked()
			tc.allow(&allowed)
			tc.want(&want)
			got, left := allowed.narrow(given)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got  %+v\nwant %+v", got, want)
			}
			if !slices.Equal(left, tc.left) {
				t.Errorf("rejected %v, want %v", left, tc.left)
			}
			if !reflect.DeepEqual(given, asked()) {
				t.Errorf("the section given was changed: %+v", given)
			}
		})
	}
}

// A switch the map doesn't give isn't reported as refused.
func TestNothingIsLeftOutOfAMapThatAsksForLess(t *testing.T) {
	_, b := newTestSpace(t).sections()
	if _, left := (Allowed{Transports: []string{memory.Name}}).narrow(b); left != nil {
		t.Errorf("rejected %v", left)
	}
}

// config.json's lists are what the node allows.
func TestTheConfigsListsAreWhatIsAllowed(t *testing.T) {
	for file, want := range map[string]Allowed{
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
				config := WorkerConfig{Keys: s.a, Trust: s.trust(), Map: env, Allowed: everything}
				config.Allowed.Relay = allowed
				sent, err := config.Encode()
				if err != nil {
					t.Fatal(err)
				}
				if config, err = DecodeWorkerConfig(sent); err != nil {
					t.Fatal(err)
				}
				a := newRunningNode()
				dp := workerDataPlane(a.dataPlane(t, reg, NodeKeys{}, nil), config, slog.New(slog.NewTextHandler(a.log, nil)), worker.NewSeeds(), nil, testWays())
				dp.membership = membershipOf(t, m, config.Keys, true, config.Allowed)
				dp.Inbound = DirectInbound(reg)
				a.run(t, dp)
				startNode(t, reg, c, m)
				b := startNode(t, reg, s.b, m)
				if allowed {
					b.ping(t, b4, c4)
					return
				}
				linked := func() bool {
					ns := neighborsOf(a.status())
					return len(ns) == 2 && ns[0].Up && ns[1].Up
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
func startServer(t *testing.T, s *testSpace, dir string, allowed Allowed) (*Node, *fakeSupervisor, chan<- []byte, func()) {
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
	go func() {
		if !n.takeHost(ctx, reg, maps) {
			done <- nil
			return
		}
		done <- n.serverSpaces(sup, reg).run(ctx, maps)
	}()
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
		allowed := Allowed{Transports: []string{memory.Name}, Ingress: true}
		check := func(n *Node, sup *fakeSupervisor, version uint64, inbound int) {
			t.Helper()
			soon(t, func() bool { st := n.Status(); return st.MapVersion == version && st.Connection == ConnectionServing })
			sp, ls, _ := sup.last()
			if len(sp) != 1 || sp[0].Egress != (supervisor.EgressGrant{}) || len(sp[0].Inbound[memory.Name]) != inbound {
				t.Errorf("version %d: spaces %+v, want no egress and %d inbound links", version, sp, inbound)
			}
			if len(ls) != 1 || ls[0].Transport != memory.Name {
				t.Errorf("version %d: listeners %+v", version, ls)
			}
			if c, err := DecodeWorkerConfig(sp[0].Config); err != nil || !reflect.DeepEqual(c.Allowed, allowed) {
				t.Errorf("version %d: the worker is allowed %+v, %v", version, c.Allowed, err)
			}
			st := n.Status()
			if want := []Rejected{{What: "egress", Why: domain.SwitchNotAllowed}, {What: "udp listener", Why: domain.TransportNotAllowed}}; !slices.Equal(st.Rejected, want) {
				t.Errorf("version %d: rejected %v, want %v", version, st.Rejected, want)
			}
			if h := st.Health(); h.Level != HealthDegraded || !slices.Equal(h.Problems, []Problem{ProblemSwitchNotAllowed, ProblemTransportNotAllowed}) {
				t.Errorf("version %d: health %+v", version, h)
			}
		}

		n, sup, maps, stop := startServer(t, s, dir, allowed)
		soon(t, func() bool { return n.Status().Connection == ConnectionServing })
		if st := n.Status(); len(st.Rejected) != 0 || st.Health().Level != HealthOK {
			t.Fatalf("on a map that asks for nothing more: %+v", st)
		}
		maps <- s.buildEditing(t, 2, s.a, asksForMore)
		check(n, sup, 2, 1)
		revoked := s.buildEditing(t, 3, s.a, func(sec *netmap.Section) { asksForMore(sec); sec.Inbound, sec.Peers = nil, nil })
		maps <- revoked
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
				return st.IsolationMismatch && st.MapVersion == version && st.Connection == ConnectionRemoved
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
		soon(t, func() bool { st := n.Status(); return st.Connection == ConnectionServing && !st.IsolationMismatch })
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
		st := b.tunnel(t, ConnectionRunning)
		if want := []Rejected{{What: "link to " + s.a.ID.String() + " over " + memory.Name, Why: domain.TransportNotAllowed}}; !slices.Equal(st.Rejected, want) {
			t.Errorf("rejected %v, want %v", st.Rejected, want)
		}
		h := st.Health()
		if len(neighborsOf(st)) != 0 || h.Level != HealthDown || !slices.Contains(h.Problems, ProblemNoLinkUp) || !slices.Contains(h.Problems, ProblemTransportNotAllowed) {
			t.Errorf("health %+v, neighbors %+v", h, neighborsOf(st))
		}
		if e := dataplane.DialedEndpoints(b.node.membership.Section(), reg, false); len(e) != 0 {
			t.Errorf("the kill switch lets out %v", e)
		}
	})
}
