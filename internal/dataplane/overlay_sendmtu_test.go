package dataplane_test

import (
	"encoding/json"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

// udp's max_send_mtu caps the network MTU its links are budgeted on, the
// map's for the link or udp's default, never raising either; unset
// (or 0), a link keeps it.
func TestUDPsMaxSendMTUCapsTheBudget(t *testing.T) {
	budget := func(maxSend string, fromMap int) int {
		t.Helper()
		u := udp.New(udp.Options{})
		if maxSend != "" {
			if err := u.Configure(json.RawMessage(`{"max_send_mtu":` + maxSend + `}`)); err != nil {
				t.Fatal(err)
			}
		}
		reg, err := transport.NewRegistry(u)
		if err != nil {
			t.Fatal(err)
		}
		m, _ := dataplane.LinkBudgetsOf(&dataplane.PathConfig{}, &dataplane.InboundConfig{}, reg).Budget("udp", transport.Shaping{}, fromMap)
		return m
	}
	for _, tc := range []struct {
		maxSend string
		fromMap int
		want    int // the network MTU budgeted on
	}{
		{"", 0, udp.DefaultLinkMTU},
		{"0", 0, udp.DefaultLinkMTU},
		{"1400", 0, 1400},
		{"1500", 0, udp.DefaultLinkMTU},
		{"0", 1400, 1400},
		{"1400", 1300, 1300},
		{"1300", 1400, 1300},
	} {
		if got, want := budget(tc.maxSend, tc.fromMap), tc.want-180; got != want {
			t.Errorf("max_send_mtu %q, the map's %d: budget %d, want %d", tc.maxSend, tc.fromMap, got, want)
		}
	}
}
