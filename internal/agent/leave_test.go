package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
)

// A machine that joined by a link leaves, and joins another space by a link with other
// switches, over the config.json that the first joining wrote.
func TestAMachineLeavesAndJoinsAnotherSpace(t *testing.T) {
	inJoinBubble(t, func(t *testing.T, s *joinSpace, m *joinMachine) {
		m.start()
		m.join(s)
		m.reaches(domain.JoinWaiting)
		s.publish(s.request())
		n := m.joined(s)
		adapters, err := n.Adapters(nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		ended := make(chan error, len(adapters))
		for _, a := range adapters {
			go func() { ended <- a.Run(ctx) }()
		}
		if err := errors.Join(n.SetKillSwitch(t.Context(), true), n.SetAllowLocalNetwork(t.Context(), true), n.Leave(t.Context())); err != nil {
			t.Fatal(err)
		}
		if err := <-ended; !errors.Is(err, ErrRestart) {
			t.Fatalf("ended with %v", err)
		}
		stop()
		for range adapters[1:] {
			<-ended
		}

		other := newJoinSpace(t)
		m.reg, m.blobs = other.reg, blobs.Net{Listen: other.overlay.Listen, Dial: other.overlay.Dial}
		m.start()
		for _, dir := range []string{m.cfg.DataDir, m.cfg.CacheDir} {
			if left, err := os.ReadDir(dir); len(left) != 0 {
				t.Errorf("left in %s: %v, %v", filepath.Base(dir), left, err)
			}
		}
		if st := m.n.Status(); !slices.Equal(st.Health().Problems, []Problem{ProblemNoSpace}) {
			t.Errorf("once out: %+v", st)
		}
		if err := m.n.StopJoin(); err != nil {
			t.Fatal(err)
		}
		if _, err := m.n.Join(context.Background(), domain.JoinRequest{Link: other.text(), Name: "laptop", LAN: true, ConnectOnBoot: new(true), AllowLocalNetwork: new(true)}); err != nil {
			t.Fatal(err)
		}
		if st := m.n.Status(); !st.ConnectOnBoot || !st.KillSwitch.AllowLocalNetwork {
			t.Errorf("what was chosen before isn't while it joins: %+v", st)
		}
		// The first link may come to nothing.
		if err := m.n.StopJoin(); err != nil {
			t.Fatal(err)
		}
		if _, err := m.n.Join(context.Background(), domain.JoinRequest{Link: other.text(), Name: "laptop", LAN: true}); err != nil {
			t.Fatal(err)
		}
		m.reaches(domain.JoinWaiting)
		other.publish(other.request())
		if got := m.joined(other).Settings(); got.Mode != domain.ModeLAN || got.KillSwitch || !got.AllowLocalNetwork || !got.ConnectOnBoot {
			t.Errorf("in the second space: %+v", got)
		}
	})
}

// A service that would end without its space refuses to leave it, and changes nothing.
func TestLeavingNeedsAServiceThatWaitsForALink(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"-no-config": func(c *Config) { c.NoConfig = true },
		"-map": func(c *Config) {
			at := filepath.Join(filepath.Dir(c.DataDir), "map.bin")
			if err := os.Rename(c.MapPath(), at); err != nil {
				t.Fatal(err)
			}
			c.MapFile = at
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestSpace(t)
			cfg := testConfig(s.nodeDir(t, s.b, 1))
			change(&cfg)
			n, err := Prepare(cfg, Logs{}, testPlatform())
			if err != nil {
				t.Fatal(err)
			}
			if err := n.Leave(context.Background()); !errors.Is(err, domain.ErrFilesElsewhere) {
				t.Errorf("leaving: %v", err)
			}
		})
	}
}
