package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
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
		ctx, stop := context.WithCancelCause(t.Context())
		var node sync.WaitGroup
		for _, a := range adapters {
			node.Go(func() {
				if err := errors.Join(a.Run(ctx), a.Close(context.Background())); err != nil {
					stop(err)
				}
			})
		}
		if err := errors.Join(n.SetKillSwitch(t.Context(), true), n.SetAllowLocalNetwork(t.Context(), true), n.Leave(t.Context())); err != nil {
			t.Fatal(err)
		}
		node.Wait()
		if err := context.Cause(ctx); !errors.Is(err, ErrLeft) {
			t.Fatalf("ended with %v", err)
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
		if _, err := m.n.Join(domain.JoinRequest{Link: other.text(), Name: "laptop", LAN: true}); err != nil {
			t.Fatal(err)
		}
		m.reaches(domain.JoinWaiting)
		other.publish(other.request())
		if got := m.joined(other).Settings(); got.Mode != domain.ModeLAN || got.KillSwitch || got.AllowLocalNetwork {
			t.Errorf("in the second space: %+v", got)
		}
	})
}

// A service that would end without its space refuses to leave it, and changes nothing.
func TestLeavingNeedsAServiceThatWaitsForALink(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"-no-config": func(c *Config) { c.NoConfig = true },
		"no API":     func(c *Config) { c.APISocket = "" },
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
