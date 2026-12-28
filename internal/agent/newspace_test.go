package agent

import (
	"bytes"
	"encoding/hex"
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
	public, err := m.n.MakeKeys()
	if err != nil {
		s.t.Fatal(err)
	}
	r, err := m.cfg.folder().JoinRecord()
	if err != nil {
		s.t.Fatal(err)
	}
	keys := NodeKeys{ID: r.Node, Map: r.Map, WireGuard: r.WireGuard}
	if !bytes.Equal(public, folder.PublicFile(keys)) {
		s.t.Errorf("told %s, kept %v", public, keys.ID)
	}
	for _, private := range [][]byte{keys.Map[:], keys.WireGuard[:]} {
		if bytes.Contains(public, []byte(hex.EncodeToString(private))) {
			s.t.Error("a private key was told")
		}
	}
	s.b = keys
	s.publish(&join.Request{WireGuardKey: keys.WireGuard.Public(), MapKey: keys.Map.Public()})
}

func (s *joinSpace) trustFile() []byte {
	t := s.trust()
	return keyfile.SpacePublic().Text("", map[keyfile.Field]string{
		keyfile.SpaceID(): t.SpaceID.String(), keyfile.SigningPublicKey(): hex.EncodeToString(t.SigningKey), keyfile.RecoveryPublicKey(): hex.EncodeToString(t.RecoveryKey),
	})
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
		if v, err := m.n.HandInFirstMap(s.trustFile(), s.envelope); err != nil || v != s.version {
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
		for name, in := range map[string]interface {
			MakeKeys() ([]byte, error)
			HandInFirstMap(trustFile, envelope []byte) (uint64, error)
		}{"just in": m.n, "a node": n} {
			_, errKeys := in.MakeKeys()
			_, errMap := in.HandInFirstMap(s.trustFile(), s.envelope)
			if !errors.Is(errKeys, ErrAlreadyInSpace) || !errors.Is(errMap, ErrAlreadyInSpace) {
				t.Errorf("%s: %v, %v", name, errKeys, errMap)
			}
		}
		if _, err := m.n.Join(JoinRequest{Link: s.text(), LAN: true}); !errors.Is(err, ErrAlreadyInSpace) {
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
		if _, err := m.n.HandInFirstMap(s.trustFile(), s.envelope); err != nil {
			t.Fatal(err)
		}
		st := m.joined(s).Status()
		for _, name := range []string{"ingress", "relay"} {
			if !slices.Contains(st.Rejected, Rejected{What: name, Why: domain.SwitchNotAllowed}) {
				t.Errorf("rejected %v, without %s", st.Rejected, name)
			}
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
		"damaged":              {"", func(s *joinSpace, _ *joinMachine) { s.envelope = s.envelope[:len(s.envelope)-1] }, ErrMapRefused},
		"another space's":      {"", func(s *joinSpace, _ *joinMachine) { s.id = netmap.NewSpaceID() }, ErrMapRefused},
		"with other keys":      {"", func(s *joinSpace, m *joinMachine) { makeOthers(s, m) }, ErrMapRefused},
		"one that serves":      {"", func(s *joinSpace, _ *joinMachine) { s.envelope = s.buildEditing(s.t, 9, s.b, serves) }, ErrMapRefused},
		"by another transport": {`{"mode": "tunnel", "transports": {"reality": {}}}`, func(*joinSpace, *joinMachine) {}, ErrConfigDiffers},
	} {
		t.Run(name, func(t *testing.T) {
			inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
				if tc.config != "" {
					withConfig(t, filepath.Dir(m.cfg.DataDir), tc.config)
				}
				m.start()
				if _, err := m.n.HandInFirstMap(s.trustFile(), s.envelope); !errors.Is(err, ErrMapRefused) {
					t.Errorf("before it had keys: %v", err)
				}
				s.makeKeys(m)
				tc.spoil(s, m)
				if _, err := m.n.HandInFirstMap(s.trustFile(), s.envelope); !errors.Is(err, tc.want) {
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
			if _, err := m.n.HandInFirstMap(s.trustFile(), s.envelope); err != nil {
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
		m.reaches(JoinWaiting)
		if _, err := m.n.MakeKeys(); err != nil {
			t.Fatal(err)
		}
		if _, _, err := m.n.JoinProgress(); !errors.Is(err, domain.ErrNotJoining) {
			t.Errorf("the link is still under way: %v", err)
		}
		m.join(s)
		m.reaches(JoinUsed) // by the machine it was before
		m.halt()
		m.start()
		m.reaches(JoinUsed)
	})
}

// Keys that another admin's app put there over SSH stay, before the service has seen them.
func TestABeginningLeavesTheKeysThatAreThere(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		if _, err := m.cfg.folder().MakeKeys(s.trustFile()); err != nil {
			t.Fatal(err)
		}
		_, errKeys := m.n.MakeKeys()
		_, errMap := m.n.HandInFirstMap(s.trustFile(), s.envelope)
		if !errors.Is(errKeys, ErrAlreadyInSpace) || !errors.Is(errMap, ErrAlreadyInSpace) || m.hasJoinFile() {
			t.Errorf("%v, %v, a join record: %v", errKeys, errMap, m.hasJoinFile())
		}
	})
}
