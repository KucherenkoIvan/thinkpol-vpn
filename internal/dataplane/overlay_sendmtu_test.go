package dataplane_test

import (
	"encoding/json"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// udp's max_send_mtu caps the network MTU its links are budgeted on as the
// node's own link MTU does, the smaller of the two winning; unset, a link
// keeps udp's default.
func TestUDPsMaxSendMTUCapsTheBudget(t *testing.T) {
	initial := func(maxSend string, nodeMTU int) int {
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
		_, b := dataplane.AcceptedInbound(netmap.Section{}, reg, transport.SpaceID{}, nodeMTU)
		return b.Initial()
	}
	byDefault, node1400, node1300 := initial("", 0), initial("", 1400), initial("", 1300)
	if byDefault <= node1400 || node1400 <= node1300 {
		t.Fatalf("budgets %d, %d, %d: want them falling with the link MTU", byDefault, node1400, node1300)
	}
	for _, tc := range []struct {
		maxSend string
		node    int
		want    int
	}{
		{"0", 0, byDefault},
		{"1400", 0, node1400},
		{"1400", 1300, node1300},
		{"1300", 1400, node1300},
	} {
		if got := initial(tc.maxSend, tc.node); got != tc.want {
			t.Errorf("max_send_mtu %s, node %d: budget %d, want %d", tc.maxSend, tc.node, got, tc.want)
		}
	}
}
