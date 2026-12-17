package udp

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Configure takes udp's max_send_mtu: 0 or MinSendMTU to 65535, 0 when
// left out.
func TestConfigureTakesUDPsOptions(t *testing.T) {
	for options, want := range map[string]int{`{}`: 0, ``: 0, `{"max_send_mtu": 0}`: 0, `{"max_send_mtu": 756}`: 756, `{"max_send_mtu": 65535}`: 65535} {
		u := New(Options{})
		u.maxSendMTU = 1
		if err := u.Configure(json.RawMessage(options)); err != nil || u.MaxSendMTU() != want {
			t.Errorf("%q: %d, %v", options, u.MaxSendMTU(), err)
		}
	}
	for _, options := range []string{`{"max_send_mtu": 755}`, `{"max_send_mtu": 65536}`, `{"max_send_mtu": -1}`, `{"max_send_mtu": "1400"}`, `{"max_send_mtu": 1400.5}`, `{"mtu": 1400}`} {
		var oe *transport.OptionError
		if err := New(Options{}).Configure(json.RawMessage(options)); !errors.As(err, &oe) {
			t.Errorf("%s: %v", options, err)
		}
	}
}
