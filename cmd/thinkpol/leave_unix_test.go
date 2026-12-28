//go:build unix

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/agenttest"
)

func TestLeaveAsksUnlessToldNotTo(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		args   []string
		leaves bool
	}{
		"yes":             {"y\n", nil, true},
		"no":              {"n\n", nil, false},
		"nobody to ask":   {"", nil, false},
		"-yes":            {"", []string{"-yes"}, true},
		"a word too many": {"y\n", []string{"home"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			m := agenttest.New(t, connectedDevice())
			var out, errOut bytes.Buffer
			e := env{stdin: strings.NewReader(tc.answer), stdout: &out, stderr: &errOut}
			code := run(context.Background(), e, append([]string{"leave", "-socket", serveStatus(t, m)}, tc.args...))
			if left := m.Device.Conn.Restarts(); left != tc.leaves || (code == exitOK) != tc.leaves {
				t.Errorf("left %v, exit %d\n%s%s", left, code, out.String(), errOut.String())
			}
		})
	}
}
