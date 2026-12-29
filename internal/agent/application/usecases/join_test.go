package usecases_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"log/slog"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// newcomer is a machine joining by a link that lasts an hour.
type newcomer struct {
	*usecases.JoinCommands
	answers chan join.Answer // the server's
	// mapComes lets the first map come, whoever still waits for it.
	mapComes chan struct{}
	saved    domain.JoinRecord
	node     bool
	ended    error // the cause that the asking ended for
}

func newNewcomer(t *testing.T) *newcomer {
	t.Helper()
	n := &newcomer{answers: make(chan join.Answer), mapComes: make(chan struct{})}
	n.JoinCommands = inNoSpace(joins{n}, server{n})
	signing, _, _ := ed25519.GenerateKey(nil)
	link, err := join.Link{
		Server: netmap.Endpoint{Transport: linksettings.UDP, Address: netip.MustParseAddrPort("192.0.2.1:443"), Credential: []byte("the secret of the place, in a link")},
		Space:  netmap.NewSpaceID(), SigningKey: signing, Admin: netmap.GenerateNodeKey().Public(), Until: time.Now().Add(time.Hour),
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Resume(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Join(t.Context(), domain.JoinRequest{Link: link, LAN: true}); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	go n.Run(ctx)
	return n
}

func inNoSpace(j ports.JoinRepository, s ports.JoinServer) *usecases.JoinCommands {
	return &usecases.JoinCommands{Spaces: &usecases.SpaceCommands{Files: noSpaces{}}, Joins: j, Server: s, Log: slog.New(slog.DiscardHandler),
		KillSwitch: heldOff{}, Settings: &usecases.SettingsQuery{Choices: new(chosen)}, Report: heldOff{}}
}

type noSpaces struct{ ports.SpacesRepository }

type chosen struct{ domain.Choices }

func (c *chosen) Get() domain.Choices                { return c.Choices }
func (c *chosen) Change(change domain.Choices) error { c.Choices = change; return nil }

type heldOff struct{ ports.Report }

func (heldOff) Hold(context.Context, domain.MayLeave, bool) error { return nil }
func (heldOff) Remove() error                                     { return nil }
func (heldOff) KillSwitch(domain.KillSwitchStatus)                {}
func (heldOff) Chose(domain.Choices, domain.Settings)             {}

func (n *newcomer) state() domain.JoinState {
	synctest.Wait()
	p, _, _ := n.JoinProgress()
	return p.State
}

type joins struct{ *newcomer }

func (n joins) Save(j *domain.Joining) error { n.saved = j.Record(); return nil }
func (n joins) OutsideSpace() bool           { return !n.node }
func (joins) StopJoin() error                { return nil }
func (joins) Stopped() *domain.JoinRecord    { return nil }
func (joins) Transports() []string           { return nil }

func (n joins) MakeNode(*domain.Joining, netmap.NodeID, *netmap.Map) error {
	n.node = true
	return nil
}

type server struct{ *newcomer }

func (n server) Ask(ctx context.Context, _ join.Link, _ domain.JoinRecord, news chan<- ports.JoinNews) error {
	for {
		select {
		case <-ctx.Done():
			n.ended = context.Cause(ctx)
			return ctx.Err()
		case a := <-n.answers:
			news <- ports.JoinNews{Answer: &a}
		}
	}
}

func (server) Code(join.Link, domain.JoinRecord) string { return "code" }

func (n server) FirstMap(context.Context, join.Link, domain.JoinRecord, join.Approval, func(bool)) (*netmap.Map, error) {
	<-n.mapComes
	return nil, nil
}

// A request that the server has is waited for a little past the link's end, and a restart
// knows of it.
func TestAKeptJoinRequestOutlivesItsLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNewcomer(t)
		n.answers <- join.Answer{Outcome: join.Kept}
		if n.state() != domain.JoinWaiting || !n.saved.Kept {
			t.Fatalf("%s, saved as kept: %v", n.state(), n.saved.Kept)
		}
		if bubble.Pass(time.Hour + 9*time.Minute); n.state() != domain.JoinWaiting {
			t.Errorf("9 minutes after the link's end: %s", n.state())
		}
		if bubble.Pass(2 * time.Minute); n.state() != domain.JoinEnded || n.saved.Kept {
			t.Errorf("11 minutes after it: %s, saved as kept: %v", n.state(), n.saved.Kept)
		}
	})
}

// A member who turns back while the first map is on its way stays out of the space, and
// has quit only once nothing goes on.
func TestTurningBackAsTheFirstMapComes(t *testing.T) {
	for name, back := range map[string]func(*newcomer) error{
		"stops joining": (*newcomer).StopJoin,
		"quits":         func(n *newcomer) error { return n.Quit(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newNewcomer(t)
				n.answers <- join.Answer{Outcome: join.Approved, Approval: &join.Approval{}}
				if n.state() != domain.JoinApproved {
					t.Fatal(n.state())
				}
				done := make(chan error, 1)
				go func() { done <- back(n) }()
				if synctest.Wait(); name == "quits" && len(done) > 0 {
					t.Error("told that it has quit while it still joins")
				}
				close(n.mapComes)
				if err := <-done; err != nil {
					t.Error(err)
				}
				if synctest.Wait(); n.node {
					t.Error("the machine is a node")
				}
			})
		})
	}
}

// Only who stops joining takes the request back: a service that ends goes on with it later.
func TestStoppingTakesTheRequestBack(t *testing.T) {
	for name, tc := range map[string]struct {
		back func(*newcomer) error
		want error
	}{
		"stops joining": {(*newcomer).StopJoin, join.ErrWithdrawn},
		"goes back to another space": {func(n *newcomer) error {
			return n.Restart(context.Background(), func() error { return nil })
		}, join.ErrWithdrawn},
		"quits": {func(n *newcomer) error { return n.Quit(context.Background()) }, context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newNewcomer(t)
				n.answers <- join.Answer{Outcome: join.Kept}
				if err := tc.back(n); err != nil {
					t.Error(err)
				}
				if synctest.Wait(); !errors.Is(n.ended, tc.want) {
					t.Errorf("the asking ended for %v, want %v", n.ended, tc.want)
				}
			})
		})
	}
}

func TestOnceJoinedThereIsNoTurningBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNewcomer(t)
		close(n.mapComes)
		n.answers <- join.Answer{Outcome: join.Approved, Approval: &join.Approval{}}
		if n.state() != domain.JoinJoined || !n.node {
			t.Fatalf("%s, a node: %v", n.state(), n.node)
		}
		if err := n.StopJoin(); !errors.Is(err, domain.ErrAlreadyInSpace) {
			t.Errorf("stopped: %v", err)
		}
		if err := n.Quit(t.Context()); !errors.Is(err, domain.ErrNotRunning) {
			t.Errorf("quit: %v", err)
		}
	})
}

// blocked is a kill switch that can't be removed, and a status read at each of its reports.
type blocked struct {
	heldOff
	c *usecases.JoinCommands
}

func (blocked) Remove() error { return errors.New("the firewall says no") }

func (b blocked) KillSwitch(domain.KillSwitchStatus) { _, _, _ = b.c.JoinProgress() }

// Whoever quits while the kill switch can't go keeps a service that can try again, for the
// machine is blocked.
func TestAQuitThatLeavesTheMachineBlockedFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := inNoSpace(nil, nil)
		c.KillSwitch, c.Report = blocked{c: c}, blocked{c: c}
		if err := c.Resume(nil); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan bool, 1)
		go func() {
			_, quit := c.Run(ctx)
			ended <- quit
		}()
		var stuck *domain.KillSwitchNotEnforcedError
		if err := c.Quit(t.Context()); !errors.As(err, &stuck) || stuck.Reason != domain.KillSwitchRemoveFailed {
			t.Errorf("quit: %v", err)
		}
		if synctest.Wait(); len(ended) != 0 {
			t.Error("the service has ended")
		}
		if stop(); <-ended {
			t.Error("it has quit")
		}
	})
}

// A service that the system stops as the member quits has quit: it stays down.
func TestQuitAsTheSystemStopsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := inNoSpace(nil, nil)
		if err := c.Resume(nil); err != nil {
			t.Fatal(err)
		}
		quit := make(chan error, 1)
		go func() { quit <- c.Quit(t.Context()) }()
		synctest.Wait()
		ctx, stop := context.WithCancel(t.Context())
		stop()
		if joined, quit := c.Run(ctx); joined || !quit {
			t.Errorf("joined %v, quit %v", joined, quit)
		}
		if err := <-quit; err != nil {
			t.Error(err)
		}
	})
}
