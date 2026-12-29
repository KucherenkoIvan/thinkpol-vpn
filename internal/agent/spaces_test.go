package agent

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// near puts m where it reaches the nodes of s.
func (m *joinMachine) near(s *joinSpace) {
	m.reg, m.blobs = s.reg, blobs.Net{Listen: s.overlay.Listen, Dial: s.overlay.Dial}
}

// startNode is start where the files are of a machine that is in s.
func (m *joinMachine) startNode(s *joinSpace) *Node {
	m.t.Helper()
	m.near(s)
	if err := PutInPlace(m.config(), slog.New(slog.DiscardHandler)); err != nil {
		m.t.Fatal(err)
	}
	n := m.isMember(s)
	if got := n.State().Trust.SpaceID; got != s.id {
		m.t.Fatalf("runs in %v, want %v", got, s.id)
	}
	adapters, err := n.Adapters(nil)
	if err != nil {
		m.t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	ended, done := make(chan error, len(adapters)), make(chan error, 1)
	for _, a := range adapters {
		go func() { ended <- a.Run(ctx) }()
	}
	go func() {
		err := <-ended
		stop()
		for range adapters[1:] {
			<-ended
		}
		done <- err
		close(done)
	}()
	m.stop, m.done = stop, done
	m.t.Cleanup(func() { stop(); <-done })
	return n
}

// goesOn waits for the end of a run that has the service go on from the files.
func (m *joinMachine) goesOn() {
	m.t.Helper()
	select {
	case err := <-m.done:
		if !errors.Is(err, ErrRestart) {
			m.t.Fatalf("ended with %v", err)
		}
	case <-time.After(time.Minute):
		m.t.Fatal("it runs on")
	}
}

// approved has s's admin let m in, whose join link is asked with, and m's node of s run.
func (m *joinMachine) approved(s *joinSpace) *Node {
	m.t.Helper()
	m.reaches(domain.JoinWaiting)
	s.publish(s.request())
	m.reaches(domain.JoinJoined)
	m.goesOn()
	return m.startNode(s)
}

// member is a machine that joined s, with the kill switch on.
func (m *joinMachine) member(s *joinSpace) *Node {
	m.t.Helper()
	m.firewall = &memKillSwitches{}
	m.start()
	m.join(s)
	n := m.approved(s)
	if err := n.SetKillSwitch(m.t.Context(), true); err != nil {
		m.t.Fatal(err)
	}
	return n
}

// holds checks that the kill switch is in place, and always was.
func (m *joinMachine) holds(when string) {
	m.t.Helper()
	if m.firewall.rules() == nil || m.firewall.removed() != 0 {
		m.t.Errorf("%s: the kill switch is in place: %v, removed %d times", when, m.firewall.rules() != nil, m.firewall.removed())
	}
}

func (m *joinMachine) data(names ...string) string {
	return filepath.Join(append([]string{m.cfg.DataDir}, names...)...)
}

// others are the spaces that st shows beside the active one.
func others(st Status) domain.Spaces {
	return slices.DeleteFunc(slices.Clone(st.Spaces), func(s domain.Space) bool { return s.Active && s.ID == st.Space })
}

// isOnly checks that the one other space is s.
func isOnly(spaces domain.Spaces, s *joinSpace) bool { return len(spaces) == 1 && spaces[0].ID == s.id }

func link(s *joinSpace) domain.JoinRequest {
	return domain.JoinRequest{Link: s.text(), Name: "laptop", LAN: true, Tunnel: true}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

func TestAMemberJoinsAnotherSpaceAndSwitches(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, home *joinSpace, m *joinMachine) {
		ctx := t.Context()
		n := m.member(home)
		own := []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchCIDR, Prefix: netip.MustParsePrefix("198.51.100.0/24")}, Action: netmap.Block}}
		if err := n.SetAddressRules(ctx, own); err != nil {
			t.Fatal(err)
		}
		homeKeys := n.State().Keys
		n.p2pMemory().Save([]byte("a way at home"))

		office := newJoinSpace(t)
		home.deviceSpaceName = "evening"
		home.publish(&join.Request{MapKey: homeKeys.Map.Public(), WireGuardKey: homeKeys.WireGuard.Public()})
		if _, err := n.HandInMap(home.envelope); err != nil && !errors.Is(err, domain.ErrMapNotNewer) {
			t.Fatal(err)
		}
		synctest.Wait() // the node takes it
		_, err := n.Joins.Join(ctx, link(home))
		if in := new(domain.InSpaceAlreadyError); !errors.Is(err, domain.ErrAlreadyInSpace) || !errors.As(err, &in) || in.ID != home.id || in.Name != "evening" {
			t.Errorf("a link to the space it is in: %v", err)
		}
		if _, err := n.Joins.Join(ctx, link(office)); err != nil {
			t.Fatal(err)
		}
		m.goesOn()
		m.holds("the old space has ended")

		m.near(office)
		m.start()
		m.reaches(domain.JoinWaiting)
		m.holds("waiting")
		if st := m.n.Status(); !st.NoSpace || !st.Joining || !isOnly(st.Spaces, home) || !st.KillSwitch.On {
			t.Errorf("waiting: %+v", st)
		}
		n = m.approved(office)
		m.holds("in the new space")
		if got := n.Settings(); !got.KillSwitch || got.Mode != domain.ModeTunnel || len(n.Settings().Rules.Rules) != 0 || n.State().Keys.Map == homeKeys.Map {
			t.Errorf("in the new space: %+v, its keys the first one's: %v", got, n.State().Keys.Map == homeKeys.Map)
		}
		if b := n.p2pMemory().Load(); b != nil {
			t.Errorf("the ways of the first space: %q", b)
		}
		if o := others(n.Status()); !isOnly(o, home) || o[0].Node != homeKeys.ID || o[0].Mode != domain.ModeTunnel {
			t.Errorf("the others: %+v", o)
		}
		if _, err := n.HandInMap(home.envelope); !errors.Is(err, domain.ErrSpaceNotActive) {
			t.Errorf("a map of the first space: %v", err)
		}
		if err := n.Spaces.Activate(ctx, netmap.NewSpaceID()); !errors.Is(err, domain.ErrUnknownSpace) {
			t.Errorf("a switch to a space that it isn't in: %v", err)
		}

		if err := n.Spaces.Activate(ctx, home.id); err != nil {
			t.Fatal(err)
		}
		m.goesOn()
		m.holds("between the two")
		n = m.startNode(home)
		m.holds("back")
		if got := n.Settings().Rules.Rules; !slices.Equal(got, own) || !n.Settings().KillSwitch || n.State().Keys != homeKeys {
			t.Errorf("back, with the address rules %v", got)
		}
		if b := n.p2pMemory().Load(); string(b) != "a way at home" {
			t.Errorf("back, its ways are %q", b)
		}

		lists := m.cfg.listsOf(office.id)
		if err := os.MkdirAll(lists, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := n.Spaces.Leave(ctx, office.id); err != nil {
			t.Fatal(err)
		}
		m.holds("the other one left")
		if st := n.Status(); len(others(st)) != 0 || st.Connection == domain.ConnectionStopped || exists(m.data(folder.SpacesDir, office.id.String())) || exists(lists) {
			t.Errorf("the other one left: %+v", st)
		}
		if err := n.Spaces.Leave(ctx, office.id); !errors.Is(err, domain.ErrUnknownSpace) {
			t.Errorf("left again: %v", err)
		}
	})
}

// Leaving is out of one space: the others stay, and nothing starts one unasked.
func TestAMemberOfTwoSpacesLeavesTheActiveOne(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, home *joinSpace, m *joinMachine) {
		ctx := t.Context()
		office := newJoinSpace(t)
		if _, err := m.member(home).Joins.Join(ctx, link(office)); err != nil {
			t.Fatal(err)
		}
		m.goesOn()
		m.near(office)
		m.start()
		n := m.approved(office)
		homeLists := m.cfg.listsOf(home.id)
		if err := errors.Join(n.SetConnectOnBoot(false), os.MkdirAll(homeLists, 0o700), n.Spaces.LeaveActive(ctx)); err != nil {
			t.Fatal(err)
		}
		m.goesOn()
		if m.firewall.rules() != nil {
			t.Error("the kill switch stays in place")
		}
		m.start()
		if st := m.n.Status(); !st.NoSpace || st.Joining || !isOnly(st.Spaces, home) || exists(m.data(SpaceDir)) {
			t.Errorf("once out: %+v", st)
		}
		if err := m.n.Spaces.Activate(ctx, home.id); err != nil {
			t.Fatal(err)
		}
		m.goesOn()
		if st := m.startNode(home).Status(); len(others(st)) != 0 || st.KillSwitch.On || st.ConnectOnBoot || !exists(homeLists) {
			t.Errorf("in the one that is left: %+v", st)
		}
	})
}

// Whoever waits for an approval may go back, which gives the joining up. The kill switch
// can be turned on and off meanwhile.
func TestAMemberGoesBackWhileWaiting(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, home *joinSpace, m *joinMachine) {
		ctx := t.Context()
		office := newJoinSpace(t)
		if _, err := m.member(home).Joins.Join(ctx, link(office)); err != nil {
			t.Fatal(err)
		}
		m.goesOn()
		m.near(office)
		m.start()
		code := m.reaches(domain.JoinWaiting).JoinCode
		for _, on := range []bool{false, true} {
			if err := m.n.SetKillSwitch(ctx, on); err != nil {
				t.Fatal(err)
			}
			if st := m.n.Status().KillSwitch; st.On != on || !st.Enforced || (m.firewall.rules() != nil) != on {
				t.Errorf("turned %v while waiting: %+v, in place: %v", on, st, m.firewall.rules() != nil)
			}
		}
		if err := m.n.Spaces.Activate(ctx, home.id); err != nil {
			t.Fatal(err)
		}
		m.goesOn()
		n := m.startNode(home)
		if m.hasJoinFile() || !n.Settings().KillSwitch || m.firewall.rules() == nil {
			t.Errorf("back: the link is still there: %v, %+v", m.hasJoinFile(), n.Status())
		}
		if _, err := n.Joins.Join(ctx, link(office)); err != nil {
			t.Fatal(err)
		}
		m.goesOn()
		m.near(office)
		m.start()
		if got := m.reaches(domain.JoinWaiting).JoinCode; got != code {
			t.Errorf("the link opened again shows %q, want %q", got, code)
		}
	})
}

// Mode lan leaves the traffic alone, so the kill switch isn't in place in such a space. It is
// again in the next one.
func TestTheKillSwitchOverASpaceInModeLAN(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, home *joinSpace, m *joinMachine) {
		ctx := t.Context()
		office := newJoinSpace(t)
		r := link(office)
		r.Tunnel = false
		if _, err := m.member(home).Joins.Join(ctx, r); err != nil {
			t.Fatal(err)
		}
		m.goesOn()
		m.near(office)
		m.start()
		n := m.approved(office)
		soon(t, func() bool { return m.firewall.rules() == nil })
		if st := n.Status(); st.Mode != domain.ModeLAN || !st.KillSwitch.On || others(st)[0].Mode != domain.ModeTunnel {
			t.Errorf("in mode lan: %+v", st)
		}
		if err := n.Spaces.Activate(ctx, home.id); err != nil {
			t.Fatal(err)
		}
		m.goesOn()
		m.startNode(home)
		soon(t, func() bool { return m.firewall.rules() != nil })
	})
}

// The kill switch is on by the space's word alone, which goes with the space.
func TestTheKillSwitchThatTheOldSpaceTurnedOn(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, home *joinSpace, m *joinMachine) {
		m.firewall = &memKillSwitches{}
		if err := errors.Join(writeJoinedConfig(m.cfg.ConfigPath, domain.ModeTunnel), m.cfg.folder().Save(folder.Space{Keys: home.b, Trust: home.trust(),
			Map: home.buildDefaults(t, home.version, netmap.Defaults{KillSwitch: new(true)})})); err != nil {
			t.Fatal(err)
		}
		n := m.startNode(home)
		soon(t, func() bool { return m.firewall.rules() != nil })
		office := newJoinSpace(t)
		if _, err := n.Joins.Join(t.Context(), link(office)); err != nil {
			t.Fatal(err)
		}
		m.goesOn()
		m.near(office)
		m.start()
		m.reaches(domain.JoinWaiting)
		m.holds("waiting")
		m.approved(office)
		m.holds("in the new space")
	})
}

func TestASpaceBeginsOnAMemberOfAnother(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, home *joinSpace, m *joinMachine) {
		ctx := t.Context()
		n := m.member(home)
		began := newJoinSpace(t)
		r, err := n.Joins.MakeKeys()
		if err != nil {
			t.Fatal(err)
		}
		m.halt() // the first map may come days later
		n = m.startNode(home)
		if again, err := n.Joins.MakeKeys(); err != nil || again.Node != r.Node {
			t.Errorf("asked again it made other keys, or %v", err)
		}
		began.b = NodeKeys{ID: r.Node, Map: r.Map, WireGuard: r.WireGuard}
		began.publish(&join.Request{WireGuardKey: r.WireGuard.Public(), MapKey: r.Map.Public()})
		if _, err := n.Joins.HandInFirstMap(ctx, home.trust(), home.envelope); err == nil {
			t.Error("it took the map of the space it is in")
		}

		// The disk fills up between the space and the word to go there.
		full := m.data("." + folder.ActiveFile + ".new")
		if err := os.Mkdir(full, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := n.Joins.HandInFirstMap(ctx, began.trust(), began.envelope); err == nil {
			t.Fatal("it says that it goes on in the new space")
		}
		if st := n.Status(); st.Space != home.id || st.Connection == domain.ConnectionStopped {
			t.Errorf("it ran no longer: %+v", st)
		}
		if err := os.Remove(full); err != nil {
			t.Fatal(err)
		}
		if v, err := n.Joins.HandInFirstMap(ctx, began.trust(), began.envelope); err != nil || v != began.version {
			t.Fatalf("version %d, %v", v, err)
		}
		m.goesOn()
		m.holds("between the two")
		n = m.startNode(began)
		if st := n.Status(); !isOnly(others(st), home) || !n.Settings().KillSwitch || m.hasJoinFile() {
			t.Errorf("in the space that began: %+v", st)
		}
		m.holds("in the space that began")
	})
}

// A space whose files don't read stops nothing. It can only be left.
func TestASpaceThatDoesntRead(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, home *joinSpace, m *joinMachine) {
		m.member(home)
		m.halt()
		broken := netmap.NewSpaceID()
		if err := os.MkdirAll(m.data(folder.SpacesDir, broken.String()), 0o700); err != nil {
			t.Fatal(err)
		}
		n := m.startNode(home)
		if o := others(n.Status()); len(o) != 1 || !o[0].Unreadable {
			t.Errorf("%+v", o)
		}
		if err := n.Spaces.Activate(t.Context(), broken); !errors.Is(err, domain.ErrSpaceUnreadable) {
			t.Errorf("a switch to it: %v", err)
		}
		if err := n.Spaces.Leave(t.Context(), broken); err != nil || exists(m.data(folder.SpacesDir, broken.String())) {
			t.Errorf("leaving it: %v", err)
		}
	})
}

// Its node would be gone before the start that refuses the files.
func TestASwitchToASpaceThatNoLongerReads(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, home *joinSpace, m *joinMachine) {
		ctx := t.Context()
		office := newJoinSpace(t)
		if _, err := m.member(home).Joins.Join(ctx, link(office)); err != nil {
			t.Fatal(err)
		}
		m.goesOn()
		m.near(office)
		m.start()
		n := m.approved(office)
		if err := os.WriteFile(m.data(folder.SpacesDir, home.id.String(), folder.MapFileName), []byte("broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := n.Spaces.Activate(ctx, home.id); !errors.Is(err, domain.ErrSpaceUnreadable) {
			t.Errorf("the switch: %v", err)
		}
		if o := others(n.Status()); !isOnly(o, home) || !o[0].Unreadable {
			t.Errorf("the others: %+v", o)
		}
		if err := n.Spaces.Leave(ctx, home.id); err != nil {
			t.Errorf("the node runs no more: %v", err)
		}
		select {
		case err := <-m.done:
			t.Errorf("the node ended: %v", err)
		default:
		}
	})
}
