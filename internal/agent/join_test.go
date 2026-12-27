package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

// joinSpace is a space whose server a has one place, the admin of it, and the
// network between them and the machine that joins.
type joinSpace struct {
	*testSpace
	t        *testing.T
	admin    netmap.NodePrivateKey
	link     join.Link
	place    netmap.Place
	reg      *transport.Registry
	overlay  *blobstest.Net
	version  uint64
	envelope []byte
	server   *runningNode
}

type (
	wire      = memory.Network // the embedded name must not hide its method Network
	memoryUDP struct{ *wire }
)

func (memoryUDP) Name() string { return linksettings.UDP }

const linkLife = 24 * time.Hour

func newJoinSpace(t *testing.T) *joinSpace {
	t.Helper()
	reg, err := transport.NewRegistry(memoryUDP{memory.NewNetwork(memory.Datagram, memory.Latency(20*time.Millisecond))})
	if err != nil {
		t.Fatal(err)
	}
	s := &joinSpace{testSpace: newTestSpace(t), t: t, admin: netmap.GenerateNodeKey(), reg: reg, overlay: blobstest.New()}
	s.secret = []byte("the secret of the place, in the link")
	s.place = netmap.Place{Node: s.b.ID, Transport: linksettings.UDP, Credential: s.secret, Until: time.Now().Add(linkLife).Truncate(time.Second)}
	s.link = join.Link{
		Server: netmap.Endpoint{Transport: linksettings.UDP, Address: s.listen, Credential: s.secret},
		Space:  s.id, SigningKey: s.trust().SigningKey, Admin: s.admin.Public(), Until: s.place.Until,
	}
	s.publish(nil)
	s.serve()
	return s
}

func (s *joinSpace) text() string {
	s.t.Helper()
	text, err := s.link.Encode()
	if err != nil {
		s.t.Fatal(err)
	}
	return text
}

// publish signs the next map, with r's machine at the place, or without r the place
// itself, and gives it to the server if it runs.
func (s *joinSpace) publish(r *join.Request) {
	s.t.Helper()
	s.version++
	a, b := s.sections()
	a.Node.Listeners[0].Transport = linksettings.UDP
	to := []netmap.Recipient{{Key: s.a.Map.Public()}}
	if r == nil {
		a.Peers, a.Inbound, a.Places = nil, nil, []netmap.Place{s.place}
	} else {
		fresh := []byte("the link secret of its very own!")
		a.Peers[0].WireGuardKey = r.WireGuardKey
		a.Inbound[0].Transport, a.Inbound[0].Credential = linksettings.UDP, fresh
		a.Inbound[0].Previous = &netmap.PreviousCredential{Credential: s.secret, Until: time.Now().Add(afterEnd).Truncate(time.Second)}
		b.Links[0].Endpoints[0].Transport, b.Links[0].Endpoints[0].Credential = linksettings.UDP, fresh
		to = append(to, netmap.Recipient{Key: r.MapKey, Section: b})
	}
	to[0].Section = a
	env, err := netmap.Build(s.signing, netmap.Contents{SpaceID: s.id, Version: s.version, RecoveryKey: s.recovery, Recipients: to})
	if err != nil {
		s.t.Fatal(err)
	}
	s.envelope = env
	if s.server != nil {
		s.server.maps <- env
	}
}

// serve starts the server on the latest map.
func (s *joinSpace) serve() {
	s.t.Helper()
	m, err := netmap.Verify(s.envelope, s.trust())
	if err != nil {
		s.t.Fatal(err)
	}
	s.server = newRunningNode()
	dp := s.server.dataPlane(s.reg, s.a, m)
	dp.Allowed.Transports = []string{linksettings.UDP}
	dp.Blobs, dp.ServeBlobs = blobs.NewOnNet(blobs.Options{Log: dp.Log, Limits: fastBlobs, Answers: serverAnswers}, blobs.Net{Listen: s.overlay.Listen, Dial: s.overlay.Dial}), true
	s.server.run(s.t, dp)
}

func (s *joinSpace) stopServer() {
	s.server.stop()
	err := <-s.server.done
	s.server.done <- err // for its cleanup
	s.server = nil
}

// request is what the admin app reads at the server.
func (s *joinSpace) request() *join.Request {
	s.t.Helper()
	s.server.report.mu.Lock()
	engine := s.server.report.engine
	s.server.report.mu.Unlock()
	waiting, _ := engine.Waiting()
	if len(waiting) != 1 {
		s.t.Fatalf("%d requests wait", len(waiting))
	}
	sealed := waiting[s.place.Node]
	r, err := join.OpenRequest(s.admin, sealed[:])
	if err != nil {
		s.t.Fatal(err)
	}
	return &r
}

// joinMachine is a machine without a space, over as many runs as a test gives it.
type joinMachine struct {
	t      *testing.T
	cfg    Config
	record *memConnectRecord
	reg    *transport.Registry
	// asking is what the host routes while the machine asks (macOS).
	asking breakHost
	blobs  blobs.Net
	// tuns counts the TUNs made: nothing else touches the host before one.
	tuns int
	// code is the real one's stand-in, which takes a second and 64 MiB.
	code func(netmap.SpaceID, []byte, netmap.WireGuardKey, netmap.NodePublicKey) string

	n    *Newcomer
	stop context.CancelFunc
	done chan error
}

func newJoinMachine(t *testing.T, s *joinSpace) *joinMachine {
	t.Helper()
	m := &joinMachine{
		t: t, cfg: located(configDir(t, nil)), record: &memConnectRecord{}, reg: s.reg, blobs: blobs.Net{Listen: s.overlay.Listen, Dial: s.overlay.Dial},
		code: func(_ netmap.SpaceID, _ []byte, w netmap.WireGuardKey, k netmap.NodePublicKey) string {
			return fmt.Sprintf("%x%x", w[:3], k[:3])
		},
	}
	m.cfg.APISocket, m.cfg.Service = "/run/none/api.sock", true
	return m
}

// config is what a start reads.
func (m *joinMachine) config() Config {
	m.t.Helper()
	cfg := m.cfg
	if err := ApplySettings(&cfg, nil); err != nil {
		m.t.Fatal(err)
	}
	return cfg
}

func (m *joinMachine) platform() Platform {
	p := testPlatform()
	p.ConnectRecord, p.BlobNet = m.record, m.blobs
	p.Transports = func(TransportOptions) (*transport.Registry, error) { return m.reg, nil }
	p.NewRouteTable = func(*slog.Logger, routetable.Guard) (RouteEnforcer, error) { return &breakTable{host: &m.asking}, nil }
	p.NewConfigurator = func(netcfg.Owner) (netcfg.Configurator, error) { return nil, nil }
	p.NewTUN = func(name string, mtu int) (wgtun.Device, error) {
		m.tuns++
		n := newRunningNode()
		m.t.Cleanup(n.stop)
		return n.virtualTUN(nil)(name, mtu)
	}
	return p
}

// prepare is a start's first half.
func (m *joinMachine) prepare() {
	m.t.Helper()
	cfg := m.config()
	if !OutsideSpace(cfg) {
		m.t.Fatal("the machine is in a space")
	}
	n, err := PrepareNewcomer(cfg, Logs{}, m.platform(), "v1.2.3")
	if err != nil {
		m.t.Fatal(err)
	}
	n.none.tuning.path, n.code = fastPaths, m.code
	m.n = n
}

func (m *joinMachine) start() {
	m.t.Helper()
	m.prepare()
	adapters, err := m.n.Adapters()
	if err != nil {
		m.t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	m.stop, m.done = stop, done
	go func() { done <- adapters[0].Run(ctx); close(done) }()
	m.t.Cleanup(func() { stop(); <-done })
}

// halt stops the service between any two of its steps: everything it knows is on
// disk by then.
func (m *joinMachine) halt() {
	m.t.Helper()
	m.stop()
	if err := <-m.done; err != nil {
		m.t.Fatalf("stopped: %v", err)
	}
}

func (m *joinMachine) join(s *joinSpace) {
	m.t.Helper()
	if _, err := m.n.Join(JoinRequest{Link: s.text(), Name: "laptop", LAN: true, Tunnel: true}); err != nil {
		m.t.Fatal(err)
	}
}

// reaches waits for the state, within a minute of the bubble's.
func (m *joinMachine) reaches(want JoinState) JoinProgress {
	m.t.Helper()
	timeout := time.After(time.Minute)
	for {
		p, changed, err := m.n.JoinProgress()
		if err != nil {
			m.t.Fatal(err)
		}
		if p.State == want {
			return p
		}
		if p.State.Final() {
			m.t.Fatalf("ended as %v, want %v", p.State, want)
		}
		select {
		case <-changed:
		case <-timeout:
			m.t.Fatalf("still %v, want %v", p.State, want)
		}
	}
}

// joined checks that the next start is a node's.
func (m *joinMachine) joined(s *joinSpace) *Node {
	m.t.Helper()
	m.reaches(JoinJoined)
	if err := <-m.done; !errors.Is(err, ErrJoined) {
		m.t.Fatalf("ended with %v", err)
	}
	return m.isMember(s)
}

func (m *joinMachine) isMember(s *joinSpace) *Node {
	m.t.Helper()
	cfg := m.config()
	if OutsideSpace(cfg) {
		m.t.Fatal("still in no space")
	}
	n, err := Prepare(cfg, Logs{}, m.platform())
	if err != nil {
		m.t.Fatal(err)
	}
	st := n.State()
	if st.Keys.ID != s.b.ID || st.Map.Header().Version != s.version || len(st.Unexpected) != 0 || !slices.Equal(st.Trust.RecoveryKey, s.recovery) {
		m.t.Errorf("starts as %v on map version %d, unexpected %q", st.Keys.ID, st.Map.Header().Version, st.Unexpected)
	}
	return n
}

func (m *joinMachine) hasJoinFile() bool {
	_, err := os.Lstat(filepath.Join(m.cfg.DataDir, JoinFile))
	return !errors.Is(err, fs.ErrNotExist)
}

func inJoinBubble(t *testing.T, f func(t *testing.T, s *joinSpace, m *joinMachine)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		s := newJoinSpace(t)
		f(t, s, newJoinMachine(t, s))
	})
}

func TestAMachineJoinsByALink(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.code = join.Code
		m.start()
		bubble.Pass(time.Hour)
		if st := m.n.Status(); !st.NoSpace || st.Joining || !slices.Equal(st.Health().Problems, []Problem{ProblemNoSpace}) {
			t.Errorf("before a link: %+v", st)
		}
		m.join(s)
		shown := m.reaches(JoinWaiting)
		r := s.request()
		if host, _ := os.Hostname(); r.Host != host || r.Name != "laptop" || r.Version != "v1.2.3" || r.System == "" || !r.LAN || !r.Tunnel {
			t.Errorf("the admin reads %+v", r)
		}
		if code := join.Code(s.id, s.secret, r.WireGuardKey, r.MapKey); shown.JoinCode != code || !shown.Until.Equal(s.link.Until) {
			t.Errorf("the machine shows %+v, the admin sees the code %s", shown, code)
		}
		if st := m.n.Status(); !st.Joining || !slices.Equal(st.Health().Problems, []Problem{ProblemJoining}) {
			t.Errorf("waiting: %+v", st)
		}
		if m.tuns != 0 {
			t.Error("a TUN before the approval")
		}
		if to := s.link.Server.Address.Addr(); runtime.GOOS == "darwin" && !slices.Equal(m.asking.want().Bypass, []netip.Addr{to}) {
			t.Errorf("the link to %v has no route: %+v", to, m.asking.want())
		}
		s.publish(r)
		n := m.joined(s)
		if n.settings().RouteScope != routetable.RouteScopeTunnel || m.hasJoinFile() {
			t.Errorf("joined with route scope %q, its link still there: %v", n.settings().RouteScope, m.hasJoinFile())
		}
		if connect, ok, _ := m.record.Load(); !ok || !connect {
			t.Error("a machine that has just joined starts disconnected")
		}
		if err := n.StopJoin(); !errors.Is(err, ErrAlreadyInSpace) {
			t.Errorf("a member's join: %v", err)
		}
		// Whoever closed the window and asks again reads how it ended.
		if p, _, err := n.JoinProgress(); err != nil || p.State != JoinJoined {
			t.Errorf("a member's progress: %+v, %v", p, err)
		}
	})
}

// A stop at any step goes on where it was: with the same keys, so the same code,
// and what the server knows.
func TestJoiningSurvivesARestart(t *testing.T) {
	waiting := func(m *joinMachine, s *joinSpace) string {
		m.start()
		m.join(s)
		return m.reaches(JoinWaiting).JoinCode
	}
	for name, steps := range map[string]func(t *testing.T, s *joinSpace, m *joinMachine){
		"before anything was sent": func(_ *testing.T, s *joinSpace, m *joinMachine) {
			m.prepare()
			m.join(s)
			m.start()
			m.reaches(JoinWaiting)
			s.publish(s.request())
		},
		"the machine, while it waits": func(t *testing.T, s *joinSpace, m *joinMachine) {
			code := waiting(m, s)
			m.halt()
			m.start()
			if again := m.reaches(JoinWaiting).JoinCode; again != code {
				t.Errorf("the code was %s, now %s", code, again)
			}
			s.publish(s.request())
		},
		"the server, while the machine waits": func(t *testing.T, s *joinSpace, m *joinMachine) {
			waiting(m, s)
			r := *s.request()
			s.stopServer()
			bubble.Pass(time.Hour)
			if p := m.reaches(JoinWaiting); p.JoinCode == "" {
				t.Error("the code went with the server")
			}
			s.serve()
			bubble.Pass(time.Minute)
			again := s.request()
			if *again != r {
				t.Errorf("asks %+v, asked %+v", again, r)
			}
			s.publish(again)
		},
		"both": func(t *testing.T, s *joinSpace, m *joinMachine) {
			code := waiting(m, s)
			m.halt()
			s.stopServer()
			s.serve()
			m.start()
			if again := m.reaches(JoinWaiting).JoinCode; again != code {
				t.Errorf("the code was %s, now %s", code, again)
			}
			s.publish(s.request())
		},
		"approved while the machine was off, past the link's end": func(_ *testing.T, s *joinSpace, m *joinMachine) {
			waiting(m, s)
			r := s.request()
			m.halt()
			bubble.Pass(linkLife - time.Hour)
			s.publish(r)
			bubble.Pass(24 * time.Hour)
			m.start()
		},
		"approved, before the map came": func(_ *testing.T, s *joinSpace, m *joinMachine) {
			m.blobs.Dial = nil
			unreachable := blobstest.New()
			m.blobs = blobs.Net{Listen: unreachable.Listen, Dial: unreachable.Dial}
			waiting(m, s)
			s.publish(s.request())
			m.reaches(JoinApproved)
			bubble.Pass(10 * time.Minute)
			m.reaches(JoinApproved)
			m.halt()
			m.blobs = blobs.Net{Listen: s.overlay.Listen, Dial: s.overlay.Dial}
			m.start()
		},
	} {
		t.Run(name, func(t *testing.T) {
			inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
				steps(t, s, m)
				m.joined(s)
			})
		})
	}
}

// A key read as nothing would send the join request with a switch the member didn't
// turn off.
func TestAJoinFileWithAnUnknownKeyIsRefused(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		m.join(s)
		m.reaches(JoinWaiting)
		m.halt()
		file := filepath.Join(m.cfg.DataDir, JoinFile)
		saved, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, file, bytes.Replace(saved, []byte(`"lan"`), []byte(`"overlay"`), 1), 0o600)
		if _, err := PrepareNewcomer(m.config(), Logs{}, m.platform(), ""); !errors.As(err, new(*ConfigError)) {
			t.Errorf("started: %v", err)
		}
	})
}

// Whatever part of the files a crash leaves, the next start joins, or has joined.
func TestJoiningSurvivesACrashWhileItSaves(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		m.join(s)
		m.reaches(JoinWaiting)
		link := filepath.Join(m.cfg.DataDir, JoinFile)
		join, err := os.ReadFile(link)
		if err != nil {
			t.Fatal(err)
		}
		s.publish(s.request())
		m.joined(s)

		saved := []string{m.cfg.ConfigPath, filepath.Join(m.cfg.DataDir, PreferencesFile), filepath.Join(m.cfg.spaceDir(), NodeKeyFile), filepath.Join(m.cfg.spaceDir(), TrustFile), m.cfg.MapPath()}
		data := map[string][]byte{}
		for _, path := range saved {
			if data[path], err = os.ReadFile(path); err != nil {
				t.Fatal(err)
			}
		}
		for n := range saved {
			for i, path := range saved {
				if i < n {
					writeFile(t, path, data[path], 0o600)
				} else if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			writeFile(t, link, join, 0o600)
			m.start()
			m.joined(s)
			if m.hasJoinFile() {
				t.Errorf("after a crash with %d files saved the link is still there", n)
			}
		}

		// The last step left undone is the node's start's.
		writeFile(t, link, join, 0o600)
		if _, err := m.isMember(s).Adapters(nil); err != nil || m.hasJoinFile() {
			t.Errorf("a member's start: %v, the link is still there: %v", err, m.hasJoinFile())
		}
	})
}

// The mode and the kill switch are the member's own from the first start, over
// config.json's; the kill switch is only the tunnel's to choose, and what the
// member chose before stays.
func TestTheSettingsFollowTheJoinsSwitches(t *testing.T) {
	const network = `{"mode": "lan", "device": {"defaults": {"kill_switch": true}}, "transports": {"udp": {}}}`
	for name, tc := range map[string]struct {
		config             string
		tunnel, killSwitch bool
		scope              routetable.RouteScope
		on                 bool
	}{
		"the space's machines alone":     {"", false, true, routetable.RouteScopeLAN, false},
		"the tunnel and the kill switch": {"", true, true, routetable.RouteScopeTunnel, true},
		"the tunnel without the switch":  {"", true, false, routetable.RouteScopeTunnel, false},
		"over a config.json, both":       {network, true, false, routetable.RouteScopeTunnel, false},
		"over a config.json, no tunnel":  {network, false, false, routetable.RouteScopeLAN, true},
	} {
		t.Run(name, func(t *testing.T) {
			inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
				if tc.config != "" {
					withConfig(t, filepath.Dir(m.cfg.DataDir), tc.config)
				}
				if err := os.MkdirAll(m.cfg.DataDir, 0o700); err != nil {
					t.Fatal(err)
				}
				writePreferences(t, m.cfg, &preferencesv1.Preferences{AllowLocalNetwork: proto.Bool(true)})
				m.start()
				if _, err := m.n.Join(JoinRequest{Link: s.text(), LAN: true, Tunnel: tc.tunnel, KillSwitch: tc.killSwitch}); err != nil {
					t.Fatal(err)
				}
				m.reaches(JoinWaiting)
				r := s.request()
				if r.Tunnel != tc.tunnel || !r.LAN || r.Name != "" {
					t.Errorf("asked %+v", r)
				}
				s.publish(r)
				if got := m.joined(s).settings(); got.RouteScope != tc.scope || got.KillSwitch != tc.on || !got.AllowLocalNetwork {
					t.Errorf("runs with %+v, want %s, kill switch %v, local-network", got, tc.scope, tc.on)
				}
			})
		})
	}
}

func TestALinkThatDoesntWorkSaysWhy(t *testing.T) {
	refuse := func(m *joinMachine) {
		reg, err := transport.NewRegistry(refusingUDP{memoryUDP{memory.NewNetwork(memory.Datagram)}})
		if err != nil {
			m.t.Fatal(err)
		}
		m.reg = reg
	}
	for name, tc := range map[string]struct {
		want  JoinState
		steps func(s *joinSpace, m *joinMachine)
	}{
		"declined": {JoinDeclined, func(s *joinSpace, m *joinMachine) {
			m.start()
			m.join(s)
			m.reaches(JoinWaiting)
			s.place.Declined = true
			s.publish(nil)
		}},
		"used by another machine": {JoinUsed, func(s *joinSpace, m *joinMachine) {
			first := newJoinMachine(s.t, s)
			first.start()
			first.join(s)
			first.reaches(JoinWaiting)
			m.start()
			m.join(s)
		}},
		"expired before it was opened": {JoinEnded, func(s *joinSpace, m *joinMachine) {
			bubble.Pass(linkLife)
			refuse(m)
			m.start()
			m.join(s)
		}},
		"expired while it waited": {JoinEnded, func(s *joinSpace, m *joinMachine) {
			m.start()
			m.join(s)
			m.reaches(JoinWaiting)
			bubble.Pass(linkLife + waitingAfterEnd)
		}},
		"unknown to the server, or a wrong clock": {JoinEnded, func(s *joinSpace, m *joinMachine) {
			refuse(m)
			m.start()
			m.join(s)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
				tc.steps(s, m)
				m.reaches(tc.want)
				if st := m.n.Status(); st.Joining || !st.NoSpace || m.tuns != 0 {
					t.Errorf("then: %+v, %d TUNs", st, m.tuns)
				}
				// A restart hears the same.
				m.halt()
				m.start()
				m.reaches(tc.want)
				bubble.Pass(time.Hour)
			})
		})
	}
}

// refusingUDP's server answers as somebody else.
type refusingUDP struct{ memoryUDP }

func (refusingUDP) Dialer() transport.Dialer { return refusingUDP{} }

func (refusingUDP) Dial(context.Context, string, transport.DialConfig) (transport.Link, error) {
	return nil, fmt.Errorf("dial: %w", reality.ErrNotAuthenticated)
}

// The server may be starting: it answers as somebody else for a while.
func TestAWaitingMachineIsNotSentAwayByAServerThatStarts(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		m.join(s)
		m.reaches(JoinWaiting)
		m.halt()
		real := m.reg
		refusing, err := transport.NewRegistry(refusingUDP{memoryUDP{memory.NewNetwork(memory.Datagram)}})
		if err != nil {
			t.Fatal(err)
		}
		m.reg = refusing
		m.start()
		bubble.Pass(time.Hour)
		m.reaches(JoinConnecting)
		m.halt()
		m.reg = real
		m.start()
		m.reaches(JoinWaiting)

		// Past the link's end it isn't waited for, but the approval isn't lost.
		m.halt()
		s.publish(s.request())
		bubble.Pass(linkLife)
		m.reg = refusing
		m.start()
		m.reaches(JoinEnded)
		m.halt()
		m.reg = real
		m.start()
		m.joined(s)
	})
}

// A map the link's key signed is no use to a machine it has no section for, nor to
// one it takes for another.
func TestAMapForAnotherMachineIsNotTaken(t *testing.T) {
	s := newTestSpace(t)
	l := join.Link{Space: s.id, SigningKey: s.trust().SigningKey}
	envelope := s.build(t, 1)
	if m, err := checkFirstMap(envelope, l, s.b); err != nil || m == nil {
		t.Errorf("its own map: %v", err)
	}
	stranger, renamed := NodeKeys{ID: s.b.ID, Map: netmap.GenerateNodeKey(), WireGuard: s.b.WireGuard}, s.b
	renamed.ID = s.a.ID
	for name, keys := range map[string]NodeKeys{"no section": stranger, "another id": renamed} {
		if _, err := checkFirstMap(envelope, l, keys); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func TestAMapTheLinkDoesntVouchForIsNotTaken(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		other, _, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		s.link.SigningKey = other
		m.start()
		m.join(s)
		m.reaches(JoinWaiting)
		s.publish(s.request())
		m.reaches(JoinApproved)
		bubble.Pass(time.Hour)
		m.reaches(JoinApproved)
		if m.tuns == 0 {
			t.Error("no tunnel, so no map was looked at")
		}
		if !OutsideSpace(m.config()) {
			t.Error("the machine is in the space")
		}
		if _, err := os.Lstat(m.cfg.spaceDir()); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("something of the space was saved: %v", err)
		}
	})
}

// Whoever stops the service is waiting for its end, not for a node's start.
func TestAStopWhileItSavesIsAStop(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		m.record.saved = m.stop
		m.join(s)
		m.reaches(JoinWaiting)
		s.publish(s.request())
		m.reaches(JoinJoined)
		m.halt()
		m.isMember(s)
	})
}

func TestStopJoinForgetsTheLink(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		m.join(s)
		code := m.reaches(JoinWaiting).JoinCode
		if p, err := m.n.Join(JoinRequest{Link: s.text(), LAN: true}); err != nil || p.State != JoinWaiting || p.JoinCode != code {
			t.Errorf("the same link again: %+v, %v", p, err)
		}
		// What a crash before the map was saved leaves.
		if err := os.MkdirAll(m.cfg.spaceDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(m.cfg.spaceDir(), NodeKeyFile), nodeKeyText(s.b), 0o600)
		writeFile(t, filepath.Join(m.cfg.spaceDir(), TrustFile), trustText(s.trust()), 0o600)
		if err := m.n.StopJoin(); err != nil {
			t.Fatal(err)
		}
		bubble.Pass(time.Minute)
		if _, _, err := m.n.JoinProgress(); !errors.Is(err, ErrNotJoining) || m.hasJoinFile() || m.n.Status().Joining {
			t.Errorf("%v, the link is still there: %v", err, m.hasJoinFile())
		}
		if st := s.server.status(); st.DataPlane == nil {
			t.Fatal("the server is down")
		}
		s.publish(s.request()) // the request stays, and nobody comes for it
		bubble.Pass(time.Minute)
		if err := m.n.StopJoin(); err != nil {
			t.Errorf("without a link: %v", err)
		}
		m.halt()
		if !OutsideSpace(m.config()) {
			t.Error("joined all the same")
		}
	})
}

func TestAnotherLinkReplacesTheFirst(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		dead := *s
		dead.link.Server.Address = netip.MustParseAddrPort("192.0.2.9:443")
		m.join(&dead)
		bubble.Pass(time.Hour)
		m.reaches(JoinConnecting)
		m.join(s)
		m.reaches(JoinWaiting)
		s.publish(s.request())
		m.joined(s)
	})
}

func TestJoinRefusals(t *testing.T) {
	const network = `{"mode": "lan", "transports": {"udp": {}}}`
	inJoinBubble(t, func(t *testing.T, s *joinSpace, _ *joinMachine) {
		realityLink := s.link
		settings, err := proto.Marshal(&transportv1.RealityDialSettings{ServerName: "www.example.net", PublicKey: append([]byte{9}, make([]byte, 31)...)})
		if err != nil {
			t.Fatal(err)
		}
		realityLink.Server.Transport, realityLink.Server.Credential, realityLink.Server.Settings = linksettings.Reality, []byte("8 bytes!"), settings
		overReality, err := realityLink.Encode()
		if err != nil {
			t.Fatal(err)
		}
		for name, tc := range map[string]struct {
			config string
			r      JoinRequest
			want   error
		}{
			"no link":                     {"", JoinRequest{Link: "https://example.net/", LAN: true}, join.ErrLink},
			"both off":                    {"", JoinRequest{Link: s.text()}, join.ErrNothingAsked},
			"no name":                     {"", JoinRequest{Link: s.text(), LAN: true, Name: "Ann's laptop"}, ErrBadJoinName},
			"a transport it doesn't list": {network, JoinRequest{Link: overReality, LAN: true}, ErrConfigDiffers},
			"another mode in the config":  {network, JoinRequest{Link: s.text(), LAN: true, Tunnel: true}, nil},
			"no config":                   {"", JoinRequest{Link: overReality, Tunnel: true}, nil},
		} {
			m := newJoinMachine(t, s)
			if tc.config != "" {
				withConfig(t, filepath.Dir(m.cfg.DataDir), tc.config)
			}
			m.prepare()
			if _, err := m.n.Join(tc.r); !errors.Is(err, tc.want) || m.hasJoinFile() != (tc.want == nil) {
				t.Errorf("%s: %v, want %v; on disk: %v", name, err, tc.want, m.hasJoinFile())
			}
		}
	})
}

// Only what is certainly no member's runs without a space; everything half there
// is an error, as before.
func TestOutsideSpace(t *testing.T) {
	s := newTestSpace(t)
	for name, tc := range map[string]struct {
		root string
		args []string
		edit func(t *testing.T, c *Config)
		want bool
	}{
		"nothing at all":    {configDir(t, nil), nil, nil, true},
		"a device's config": {configDir(t, []byte(`{"mode": "lan", "transports": {"udp": {}}}`)), nil, nil, true},
		"a server's config": {configDir(t, []byte(`{"mode": "server", "server": {"relay": {}}, "transports": {"udp": {}}}`)), nil, nil, false},
		"a member":          {s.nodeDir(t, s.b, 1), []string{"-no-config"}, nil, false},
		"-no-config":        {configDir(t, nil), []string{"-no-config"}, nil, false},
		"a member without a map": {withConfig(t, s.nodeDir(t, s.b, 1), `{"mode": "tunnel", "transports": {"udp": {}}}`), nil, func(t *testing.T, c *Config) {
			if err := os.Remove(c.MapPath()); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		c := located(tc.root)
		c.APISocket, c.NoConfig = "/run/none/api.sock", slices.Contains(tc.args, "-no-config")
		if tc.edit != nil {
			tc.edit(t, &c)
		}
		if err := ApplySettings(&c, nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := OutsideSpace(c); got != tc.want {
			t.Errorf("%s: outside a space: %v", name, got)
		}
	}
	for name, tc := range map[string]struct {
		root, socket string
		args         []string
	}{
		"a server's flags": {configDir(t, nil), "/run/none/api.sock", []string{"-mode", "server", "-server.roles", "relay", "-transports", "udp"}},
		"a member":         {s.nodeDir(t, s.b, 1), "/run/none/api.sock", nil},
		"no local API":     {configDir(t, nil), "", nil},
	} {
		c := located(tc.root)
		c.APISocket = tc.socket
		if err := ApplySettings(&c, configFlags(t, tc.args...)); !errors.As(err, new(noConfigError)) {
			t.Errorf("%s, without a config.json: %v", name, err)
		}
	}
}
