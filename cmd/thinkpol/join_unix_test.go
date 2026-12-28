//go:build unix

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/agenttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
)

// onceShown has then happen once text is in what is printed.
type onceShown struct {
	bytes.Buffer
	text string
	then func()
}

func (w *onceShown) Write(b []byte) (int, error) {
	shown := strings.Contains(w.String(), w.text)
	n, err := w.Buffer.Write(b)
	if !shown && strings.Contains(w.String(), w.text) {
		w.then()
	}
	return n, err
}

// join takes its flags on either side of the link, shows the code, and exits by
// how it ended; without a link it shows the same.
func TestJoinShowsTheCodeAndExitsByTheEnd(t *testing.T) {
	both := domain.JoinRequest{Link: agenttest.Link(t), LAN: true, Tunnel: true, KillSwitch: true}
	ends := map[join.Outcome]string{}
	for _, tc := range []struct {
		name string
		args []string
		end  join.Outcome
		code int
		want domain.JoinRequest
	}{
		{"joined", []string{both.Link}, join.Approved, exitOK, both},
		{"flags before the link", []string{"-name", "laptop", "-tunnel=false", both.Link}, join.Approved, exitOK, domain.JoinRequest{Link: both.Link, Name: "laptop", LAN: true, KillSwitch: true}},
		{"flags after the link", []string{both.Link, "-lan=false", "-name", "laptop"}, join.Approved, exitOK, domain.JoinRequest{Link: both.Link, Name: "laptop", Tunnel: true, KillSwitch: true}},
		{"without the kill switch", []string{both.Link, "-kill-switch=false"}, join.Approved, exitOK, domain.JoinRequest{Link: both.Link, LAN: true, Tunnel: true}},
		{"watching", nil, join.Approved, exitOK, both},
		{"used", []string{both.Link}, join.Used, exitFailure, both},
		{"declined", []string{both.Link}, join.Declined, exitFailure, both},
		{"ended", []string{both.Link}, join.Ended, exitFailure, both},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := agenttest.New(t, agent.Status{NoSpace: true})
			if tc.args == nil {
				if _, err := m.Join.Join(t.Context(), both); err != nil {
					t.Fatal(err)
				}
			}
			m.Server <- join.Kept
			stdout, stderr := onceShown{text: agenttest.JoinCode, then: func() { m.Server <- tc.end }}, bytes.Buffer{}
			code := run(context.Background(), env{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr}, append([]string{"join", "-socket", serveStatus(t, m)}, tc.args...))
			if code != tc.code || m.Joining.JoinRequest != tc.want {
				t.Errorf("exit %d, asked %+v; want %d, %+v\n%s%s", code, m.Joining.JoinRequest, tc.code, tc.want, stdout.String(), stderr.String())
			}
			_, end, shown := strings.Cut(stdout.String(), agenttest.JoinCode)
			if !shown {
				t.Errorf("no code in %q", stdout.String())
			}
			_, end, _ = strings.Cut(end, "\n\n")
			ends[tc.end] = end
		})
	}
	said := map[string]bool{}
	for state, text := range ends {
		if said[text] || strings.TrimSpace(text) == "" {
			t.Errorf("%v says what another end does, or nothing: %q", state, text)
		}
		said[text] = true
	}
}

func TestJoinCancelAsksNothingElse(t *testing.T) {
	m := agenttest.New(t, agent.Status{NoSpace: true})
	socket, link := serveStatus(t, m), agenttest.Link(t)
	if _, err := m.Join.Join(t.Context(), domain.JoinRequest{Link: link, LAN: true}); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runCLI(t, "join", "-socket", socket, "-cancel", link); code != exitUsage || m.Joining == nil {
		t.Errorf("-cancel with a link: exit %d, joining %v", code, m.Joining)
	}
	if code, _, stderr := runCLI(t, "join", "-socket", socket, "-cancel"); code != exitOK || m.Joining != nil {
		t.Errorf("-cancel: exit %d, joining %v\n%s", code, m.Joining, stderr)
	}
}
