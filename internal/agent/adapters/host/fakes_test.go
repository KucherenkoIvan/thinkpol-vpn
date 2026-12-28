package host

import (
	"context"
	"net/netip"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// wantsTable records what reaches the host's route table.
type wantsTable struct{ wants []routetable.Want }

func (w *wantsTable) Enforce(_ context.Context, want routetable.Want) error {
	w.wants = append(w.wants, want)
	return nil
}

func (w *wantsTable) Status() dataplane.RouteTableStatus {
	return dataplane.RouteTableStatus{Enforced: true}
}
func (w *wantsTable) Changed() <-chan struct{} { return nil }
func (w *wantsTable) Close() error             { return nil }

func mustSet(t *testing.T, prefixes ...string) *lists.Set {
	t.Helper()
	var b lists.Builder
	for _, p := range prefixes {
		if err := b.AddPrefix(netip.MustParsePrefix(p)); err != nil {
			t.Fatal(err)
		}
	}
	s, _ := b.Build()
	return s
}
