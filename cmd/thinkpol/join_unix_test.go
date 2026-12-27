//go:build unix

package main

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

// joiningNode goes through states, one each time it is asked, and stays at the
// last one.
type joiningNode struct {
	exitNode
	mu      sync.Mutex
	states  []agent.JoinProgress
	asked   agent.JoinRequest
	stopped bool
}

func (n *joiningNode) Join(r agent.JoinRequest) (agent.JoinProgress, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.asked = r
	return n.states[0], nil
}

func (n *joiningNode) JoinProgress() (agent.JoinProgress, <-chan struct{}, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.states[0]
	if len(n.states) == 1 {
		return p, nil, nil
	}
	n.states = n.states[1:]
	next := make(chan struct{})
	close(next)
	return p, next, nil
}

func (n *joiningNode) StopJoin() error { n.stopped = true; return nil }

// join takes its flags on either side of the link, shows the code, and exits by
// how it ended; without a link it shows the same.
func TestJoinShowsTheCodeAndExitsByTheEnd(t *testing.T) {
	waiting := agent.JoinProgress{State: agent.JoinWaiting, Code: "417 702", Until: time.Now().Add(time.Hour)}
	both := agent.JoinRequest{Link: "thinkpol://join/x", Overlay: true, Tunnel: true, KillSwitch: true}
	ends := map[agent.JoinState]string{}
	for _, tc := range []struct {
		name string
		args []string
		end  agent.JoinState
		code int
		want agent.JoinRequest
	}{
		{"joined", []string{both.Link}, agent.JoinJoined, exitOK, both},
		{"flags before the link", []string{"-name", "laptop", "-tunnel=false", both.Link}, agent.JoinJoined, exitOK, agent.JoinRequest{Link: both.Link, Name: "laptop", Overlay: true, KillSwitch: true}},
		{"flags after the link", []string{both.Link, "-overlay=false", "-name", "laptop"}, agent.JoinJoined, exitOK, agent.JoinRequest{Link: both.Link, Name: "laptop", Tunnel: true, KillSwitch: true}},
		{"without the kill switch", []string{both.Link, "-kill-switch=false"}, agent.JoinJoined, exitOK, agent.JoinRequest{Link: both.Link, Overlay: true, Tunnel: true}},
		{"watching", nil, agent.JoinJoined, exitOK, agent.JoinRequest{}},
		{"used", []string{both.Link}, agent.JoinUsed, exitFailure, both},
		{"declined", []string{both.Link}, agent.JoinDeclined, exitFailure, both},
		{"ended", []string{both.Link}, agent.JoinEnded, exitFailure, both},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &joiningNode{states: []agent.JoinProgress{{State: agent.JoinConnecting}, waiting, {State: tc.end}}}
			code, stdout, stderr := runCLI(t, append([]string{"join", "-socket", serveStatus(t, n)}, tc.args...)...)
			if code != tc.code || n.asked != tc.want {
				t.Errorf("exit %d, asked %+v; want %d, %+v\n%s%s", code, n.asked, tc.code, tc.want, stdout, stderr)
			}
			_, end, shown := strings.Cut(stdout, waiting.Code)
			if !shown {
				t.Errorf("no code in %q", stdout)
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
	n := &joiningNode{states: []agent.JoinProgress{{State: agent.JoinWaiting}}}
	socket := serveStatus(t, n)
	if code, _, _ := runCLI(t, "join", "-socket", socket, "-cancel", "thinkpol://join/x"); code != exitUsage || n.stopped {
		t.Errorf("-cancel with a link: exit %d, stopped %v", code, n.stopped)
	}
	if code, _, stderr := runCLI(t, "join", "-socket", socket, "-cancel"); code != exitOK || !n.stopped || n.asked != (agent.JoinRequest{}) {
		t.Errorf("-cancel: exit %d, stopped %v, asked %+v\n%s", code, n.stopped, n.asked, stderr)
	}
}
