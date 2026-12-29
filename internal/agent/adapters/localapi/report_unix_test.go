//go:build unix

package localapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/agenttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// report also checks that it comes in seconds, whatever the service does.
func report(t *testing.T, socket string) string {
	t.Helper()
	start := time.Now()
	var b strings.Builder
	r := Report{Socket: socket, Command: testVersion, System: "an OS", Service: func() []string { return nil }, Words: func(err error) error { return err }}
	if err := r.Write(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*reportWait {
		t.Errorf("the report took %v", took)
	}
	t.Log(b.String())
	return b.String()
}

func holds(t *testing.T, report string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(report, w) {
			t.Errorf("the report lacks %q", w)
		}
	}
}

// A joining that is stuck is what a report is mostly for, and its link is a secret that
// errors like to quote.
func TestAReportOfAStuckJoiningHasNoLinkAndNoCode(t *testing.T) {
	s, link := serveMachine(t, me(), me(), agent.Status{NoSpace: true}), agenttest.Link(t)
	c := dial(t, s.socket)
	if _, err := c.Join(context.Background(), &localapiv1.JoinRequest{Link: link, Name: "laptop", Lan: true}); err != nil {
		t.Fatal(err)
	}
	s.node.Server <- join.Kept
	waiting := errors.New("waiting")
	if err := c.WatchJoin(context.Background(), func(p *localapiv1.JoinProgress) error {
		if p.GetJoinCode() != "" {
			return waiting
		}
		return nil
	}); !errors.Is(err, waiting) {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(s.logs, nil))
	log.Warn("the server doesn't answer", "err", fmt.Errorf("opening %s: dial udp 192.0.2.1:443: i/o timeout", link))
	got := report(t, s.socket)
	holds(t, got, "Joining a space", "state: waiting", "the server doesn't answer", "i/o timeout")
	for _, secret := range []string{link, link[len(link)/2:], agenttest.JoinCode, strings.ReplaceAll(agenttest.JoinCode, " ", ""), "192.0.2.1"} {
		if strings.Contains(got, secret) {
			t.Errorf("the report quotes %q", secret)
		}
	}
}

func TestAReportComesWithWhatAnswers(t *testing.T) {
	t.Parallel()
	hung := make(chan struct{})
	defer close(hung)
	st := agent.Status{Space: netmap.SpaceID{0xab, 1}, MapVersion: 7, DataPlane: &dataplane.Status{}}
	st.Names.Unprotected, st.Names.Causes = true, []string{"another VPN has corp.example.net"}
	s := serveMachine(t, me(), me(), st, func(o *Options) {
		o.Diagnose = func(context.Context, bool) agent.Diagnostics { <-hung; return agent.Diagnostics{} }
	})
	slog.New(slog.NewTextHandler(s.logs, nil)).Info("tunnel running")
	got := report(t, s.socket)
	holds(t, got, "service: running", "dns_not_protected", "tunnel running", "doesn't answer")
	if strings.Contains(got, "corp.example.net") {
		t.Error("the report has another VPN's domain")
	}
}

func TestAReportOfAServiceThatHangsSaysSo(t *testing.T) {
	t.Parallel()
	socket := filepath.Join(shortTempDir(t), "api.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	holds(t, report(t, socket), "service: the service is there and doesn't answer")
}
