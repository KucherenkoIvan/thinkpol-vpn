package domain_test

import (
	"errors"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

func TestAPluginIsATransportOfItsOwnName(t *testing.T) {
	for name, tc := range map[string]struct {
		calls, given, want string
		builtIn            bool
	}{
		"what it calls itself":            {calls: "pigeon", want: "pigeon"},
		"what it is given":                {calls: "pigeon", given: "raven", want: "raven"},
		"built in":                        {calls: "udp", builtIn: true},
		"given a built-in one's":          {calls: "pigeon", given: "udp", builtIn: true},
		"built in, but given another":     {calls: "udp", given: "pigeon", want: "pigeon"},
		"no name":                         {},
		"a path":                          {calls: "../../pigeon"},
		"given a path":                    {calls: "pigeon", given: "../../pigeon"},
		"a file of the plugins' folder's": {calls: ".new"},
	} {
		got, err := domain.Plugin{Name: tc.calls}.InstalledAs(tc.given, []string{"reality", "udp"})
		var refused *domain.PluginNameError
		if got != tc.want || errors.As(err, &refused) != (tc.want == "") || refused != nil && refused.BuiltIn != tc.builtIn {
			t.Errorf("%s: %q, %+v", name, got, err)
		}
	}
}
