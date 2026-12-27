package domain_test

import (
	"errors"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

func TestAPluginIsATransportOfItsOwnName(t *testing.T) {
	for name, tc := range map[string]struct {
		calls, given, want string
		refused            error
	}{
		"what it calls itself":        {calls: "pigeon", want: "pigeon"},
		"what it is given":            {calls: "pigeon", given: "raven", want: "raven"},
		"built in":                    {calls: "udp", want: "udp", refused: domain.ErrBuiltInTransport},
		"given a built-in one's":      {calls: "pigeon", given: "udp", want: "udp", refused: domain.ErrBuiltInTransport},
		"built in, but given another": {calls: "udp", given: "pigeon", want: "pigeon"},
		"no name":                     {refused: domain.ErrBadTransportName},
		"a path":                      {calls: "../../pigeon", want: "../../pigeon", refused: domain.ErrBadTransportName},
		"given a path":                {calls: "pigeon", given: "../p", want: "../p", refused: domain.ErrBadTransportName},
		"a program not installed yet": {calls: ".new", want: ".new", refused: domain.ErrBadTransportName},
	} {
		if got, err := (domain.Plugin{Name: tc.calls}).InstalledAs(tc.given, []string{"reality", "udp"}); got != tc.want || !errors.Is(err, tc.refused) {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}
