package agent

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// makeKeys has m's keys made, and s's next map name them.
func (s *joinSpace) makeKeys(m *joinMachine) {
	s.t.Helper()
	r, err := m.n.MakeKeys()
	if err != nil {
		s.t.Fatal(err)
	}
	if kept, err := m.cfg.folder().JoinRecord(); err != nil || *kept != r {
		s.t.Errorf("told %v, kept %v, %v", r.Node, kept, err)
	}
	keys := NodeKeys{ID: r.Node, Map: r.Map, WireGuard: r.WireGuard}
	s.b = keys
	s.publish(&join.Request{WireGuardKey: keys.WireGuard.Public(), MapKey: keys.Map.Public()})
}

func TestASpaceBeginsOnAMachine(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		s.makeKeys(m)
		keys := s.b
		m.halt()
		m.start() // the first map may come days later
		if st := m.n.Status(); !st.NoSpace || st.Joining {
			t.Errorf("waiting for the first map: %+v", st)
		}
		if err := m.n.StopJoin(); err != nil {
			t.Errorf("nothing to stop: %v", err)
		}
		if s.makeKeys(m); s.b != keys {
			t.Error("asked again, it made other keys")
		}
		if v, err := m.n.HandInFirstMap(t.Context(), s.trust(), s.envelope); err != nil || v != s.version {
			t.Fatalf("version %d, %v", v, err)
		}
		n := m.joined(s)
		if got := n.Settings(); got.Mode != domain.ModeTunnel || !got.KillSwitch || m.hasJoinFile() {
			t.Errorf("runs with %+v, its join record still there: %v", got, m.hasJoinFile())
		}
		// Nobody asked for more, so the rest is for the space to say.
		if from := n.Settings().Sources; from["kill_switch"] != domain.FromMember || from["allow_local_network"] != domain.BuiltIn || from["split_tunnel"] != domain.BuiltIn {
			t.Errorf("whose word it is: %v", from)
		}
		if connect, ok, _ := m.record.Load(); !ok || !connect {
			t.Error("it starts disconnected")
		}
		before := contentsOf(t, m.cfg)
		_, errKeys := m.n.MakeKeys()
		_, errMap := m.n.HandInFirstMap(t.Context(), s.trust(), s.envelope)
		if !errors.Is(errKeys, domain.ErrAlreadyInSpace) || !errors.Is(errMap, domain.ErrAlreadyInSpace) {
			t.Errorf("once more: %v, %v", errKeys, errMap)
		}
		if _, err := m.n.Join(t.Context(), domain.JoinRequest{Link: s.text(), LAN: true}); !errors.Is(err, domain.ErrAlreadyInSpace) {
			t.Errorf("a join after it: %v", err)
		}
		if after := contentsOf(t, m.cfg); !bytes.Equal(before, after) {
			t.Error("a refusal changed the machine's files")
		}
	})
}

// The first map asks the machine to let others in and relay, and nobody said in its
// config.json that it may.
func TestAFirstMapMakesNoMachineServe(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		s.makeKeys(m)
		s.envelope = s.buildEditing(t, s.version, s.b, func(b *netmap.Section) { b.Node.Ingress, b.Node.Relay = true, true })
		if _, err := m.n.HandInFirstMap(t.Context(), s.trust(), s.envelope); err != nil {
			t.Fatal(err)
		}
		st := m.joined(s).Status()
		for _, name := range []string{"ingress", "relay"} {
			if !slices.Contains(st.Rejected, domain.Rejected{What: name, Why: domain.SwitchNotAllowed}) {
				t.Errorf("rejected %v, without %s", st.Rejected, name)
			}
		}
	})
}

// A space without a server begins with one machine and no link, whatever transports its
// config.json lists.
func TestAFirstMapWithoutLinks(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		withConfig(t, filepath.Dir(m.cfg.DataDir), `{"mode": "tunnel", "transports": {"p2p": {}}}`)
		m.start()
		s.makeKeys(m)
		s.envelope = s.buildEditing(t, s.version, s.b, func(b *netmap.Section) {
			b.Links, b.Peers, b.Routes, b.Chains, b.Rules, b.Node.Tunnel = nil, nil, nil, nil, nil, true
		})
		if _, err := m.n.HandInFirstMap(t.Context(), s.trust(), s.envelope); err != nil {
			t.Fatal(err)
		}
		if st := m.joined(s).Status(); st.Mode != domain.ModeLAN {
			t.Errorf("it sends its traffic into a space without a way out: mode %q", st.Mode)
		}
	})
}

func contentsOf(t *testing.T, cfg Config) []byte {
	t.Helper()
	var all []byte
	for _, name := range []string{NodeKeyFile, TrustFile, MapFileName} {
		data, err := os.ReadFile(filepath.Join(cfg.DataDir, SpaceDir, name))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, data...)
	}
	return all
}

func TestAFirstMapThatIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		config string
		spoil  func(s *joinSpace, m *joinMachine)
		want   error
	}{
		"damaged":              {"", func(s *joinSpace, _ *joinMachine) { s.envelope = s.envelope[:len(s.envelope)-1] }, domain.ErrMapRefused},
		"another space's":      {"", func(s *joinSpace, _ *joinMachine) { s.id = netmap.NewSpaceID() }, domain.ErrMapRefused},
		"with other keys":      {"", func(s *joinSpace, m *joinMachine) { makeOthers(s, m) }, domain.ErrMapRefused},
		"one that serves":      {"", func(s *joinSpace, _ *joinMachine) { s.envelope = s.buildEditing(s.t, 9, s.b, serves) }, domain.ErrMapRefused},
		"by another transport": {`{"mode": "tunnel", "transports": {"reality": {}}}`, func(*joinSpace, *joinMachine) {}, domain.ErrConfigDiffers},
	} {
		t.Run(name, func(t *testing.T) {
			inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
				if tc.config != "" {
					withConfig(t, filepath.Dir(m.cfg.DataDir), tc.config)
				}
				m.start()
				if _, err := m.n.HandInFirstMap(t.Context(), s.trust(), s.envelope); !errors.Is(err, domain.ErrMapRefused) {
					t.Errorf("before it had keys: %v", err)
				}
				s.makeKeys(m)
				tc.spoil(s, m)
				if _, err := m.n.HandInFirstMap(t.Context(), s.trust(), s.envelope); !errors.Is(err, tc.want) {
					t.Errorf("got %v, want %v", err, tc.want)
				}
				if _, err := os.Lstat(filepath.Join(m.cfg.DataDir, SpaceDir)); err == nil || !OutsideSpace(m.config()) {
					t.Error("something of the space was saved")
				}
			})
		})
	}
}

func serves(s *netmap.Section) { s.Node.Switches = netmap.Switches{Relay: true} }

// makeOthers forgets the keys as a join link does that is given up.
func makeOthers(s *joinSpace, m *joinMachine) {
	m.join(s)
	if err := m.n.StopJoin(); err != nil {
		s.t.Fatal(err)
	}
	if _, err := m.n.MakeKeys(); err != nil {
		s.t.Fatal(err)
	}
}

// Whatever part of the files a crash leaves, the first map can come again.
func TestAFirstMapSurvivesACrashWhileItIsSaved(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		s.makeKeys(m)
		record := filepath.Join(m.cfg.DataDir, folder.JoinFile)
		waits, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		for _, lost := range [][]string{{MapFileName}, {MapFileName, TrustFile}, {MapFileName, TrustFile, NodeKeyFile}} {
			if _, err := m.n.HandInFirstMap(t.Context(), s.trust(), s.envelope); err != nil {
				t.Fatal(err)
			}
			m.joined(s)
			for _, name := range lost {
				if err := os.Remove(filepath.Join(m.cfg.DataDir, SpaceDir, name)); err != nil {
					t.Fatal(err)
				}
			}
			writeFile(t, record, waits, 0o600)
			m.start()
		}
	})
}

// The person at the computer may change their mind: the last thing they asked for counts.
func TestALinkAndABeginningReplaceEachOther(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		m.join(s)
		m.reaches(domain.JoinWaiting)
		if _, err := m.n.MakeKeys(); err != nil {
			t.Fatal(err)
		}
		if _, _, err := m.n.JoinProgress(); !errors.Is(err, domain.ErrNotJoining) {
			t.Errorf("the link is still under way: %v", err)
		}
		m.join(s)
		m.reaches(domain.JoinUsed) // by the machine it was before
		m.halt()
		m.start()
		m.reaches(domain.JoinUsed)
	})
}

// Keys that another admin's app put there over SSH stay, before the service has seen them.
func TestABeginningLeavesTheKeysThatAreThere(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		if _, err := m.cfg.folder().MakeKeys(keyfile.TrustText(s.trust())); err != nil {
			t.Fatal(err)
		}
		_, errKeys := m.n.MakeKeys()
		_, errMap := m.n.HandInFirstMap(t.Context(), s.trust(), s.envelope)
		if !errors.Is(errKeys, domain.ErrAlreadyInSpace) || !errors.Is(errMap, domain.ErrAlreadyInSpace) || m.hasJoinFile() {
			t.Errorf("%v, %v, a join record: %v", errKeys, errMap, m.hasJoinFile())
		}
	})
}
