package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// Clearing one owner failing doesn't keep the other's leftovers; an OS
// without an adapter for an owner has nothing to clear.
func TestClearingTheNetworkTriesBothOwners(t *testing.T) {
	var owners []netcfg.Owner
	clearOwner := func(o netcfg.Owner) error {
		owners = append(owners, o)
		if o == netcfg.OwnerRouteTable {
			return errors.New("no routing socket today")
		}
		return nil
	}
	h := Device{
		NewGuard:        func() routetable.Guard { return nil },
		ClearRouteTable: func(routetable.Guard) error { return clearOwner(netcfg.OwnerRouteTable) },
		ClearConfig:     clearOwner,
	}
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	h.clearNetwork(log)
	if !slices.Equal(owners, []netcfg.Owner{netcfg.OwnerRouteTable, netcfg.OwnerOverlay}) {
		t.Errorf("cleared %v", owners)
	}
	if got := out.String(); strings.Count(got, "removing a previous run's routes failed") != 1 ||
		!strings.Contains(got, "route-table: no routing socket today") {
		t.Errorf("log %q", got)
	}
	out.Reset()
	h.ClearRouteTable = func(routetable.Guard) error { return fmt.Errorf("netcfg: %w", errors.ErrUnsupported) }
	h.ClearConfig = func(netcfg.Owner) error { return fmt.Errorf("netcfg: %w", errors.ErrUnsupported) }
	h.clearNetwork(log)
	if out.Len() != 0 {
		t.Errorf("unsupported: %q", out.String())
	}
}

func TestOnlyRunningProgramsUsersGoAroundTheTunnel(t *testing.T) {
	var let [][]uint32
	around := false // the overlay alone is routed
	users := NewUsers(&Device{PassUsers: func(u []uint32, _ *firewall.Confined) error { let = append(let, u); return nil }}, func() bool { return around })
	log := slog.New(slog.DiscardHandler)
	pass := func(uid uint32, on bool) {
		t.Helper()
		if err := users.Pass(t.Context(), uid, on, log); err != nil {
			t.Fatal(err)
		}
	}
	table := &wantsTable{}
	routed := func() []uint32 { return table.wants[len(table.wants)-1].Users }
	pass(8, true)
	if len(let) != 0 {
		t.Errorf("let out %v with nothing to go around", let)
	}
	around = true // the data plane comes back routing everything
	rt := newRouteTable(table, domain.ModeTunnel, nil, func() {})
	users.follow(rt, "tun0", log)
	if err := rt.Enforce(context.Background(), dataplane.RouteTableWant{TUN: "tun0"}); err != nil {
		t.Fatal(err)
	}
	if got := routed(); !slices.Equal(got, []uint32{8}) {
		t.Errorf("routed at first: %v", got)
	}
	pass(7, true)
	enforced := len(table.wants)
	pass(7, true) // renewed: the firewall forgets, the route table doesn't
	if got := routed(); !slices.Equal(got, []uint32{7, 8}) || len(table.wants) != enforced {
		t.Errorf("routed %v, enforced %d times more", got, len(table.wants)-enforced)
	}
	pass(8, false)
	pass(7, false)
	if got := routed(); len(got) != 0 {
		t.Errorf("routed at last: %v", got)
	}
	if want := [][]uint32{{8}, {7, 8}, {7, 8}, {7}, {}}; !reflect.DeepEqual(let, want) {
		t.Errorf("let out %v, want %v", let, want)
	}
}

// A server starts on a host that a device run left its kill switch on: it would refuse the
// server's traffic.
func TestAServerTakesAwayWhatADeviceRunLeft(t *testing.T) {
	fw, restored, let := &skippedKillSwitch{}, false, []uint32{7}
	d := &Device{NewKillSwitch: func() Firewall { return fw }, RestoreDNS: func() error { restored = true; return nil }, PassUsers: func(u []uint32, _ *firewall.Confined) error { let = u; return nil }}
	Machine{Device: d, Log: slog.New(slog.DiscardHandler)}.Serve()
	if fw.closes != 1 || !restored || len(let) != 0 {
		t.Errorf("kill switch closed %d times, resolvers restored %v, users let past %v", fw.closes, restored, let)
	}
}

// Who listens for strangers is confined in the firewall whatever is routed, and routed
// around a tunnel that takes everything; the programs' users stay beside it.
func TestTheUserThatListensIsConfinedBesideThePrograms(t *testing.T) {
	type call struct {
		users    []uint32
		confined *firewall.Confined
	}
	var last call
	around := true
	users := NewUsers(&Device{PassUsers: func(u []uint32, h *firewall.Confined) error {
		last = call{slices.Clone(u), nil}
		if h != nil {
			last.confined = new(*h)
		}
		return nil
	}}, func() bool { return around })
	log := slog.New(slog.DiscardHandler)
	table := &wantsTable{}
	rt := newRouteTable(table, domain.ModeTunnel, nil, func() {})
	users.follow(rt, "tun0", log)
	if err := rt.Enforce(t.Context(), dataplane.RouteTableWant{TUN: "tun0"}); err != nil {
		t.Fatal(err)
	}
	routed := func() []uint32 { return table.wants[len(table.wants)-1].Users }
	if err := users.Pass(t.Context(), 9, true, log); err != nil {
		t.Fatal(err)
	}
	reach := firewall.Reach{UDP: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:4500")}}
	check := func(what string, users, routes []uint32, confined *firewall.Confined) {
		t.Helper()
		if !slices.Equal(last.users, users) || !slices.Equal(routed(), routes) || !reflect.DeepEqual(last.confined, confined) {
			t.Errorf("%s: let out %v, routed %v, confined %+v", what, last.users, routed(), last.confined)
		}
	}
	confine := func(r *firewall.Reach) {
		t.Helper()
		if err := users.Confine(7, r, log); err != nil {
			t.Fatal(err)
		}
	}
	confine(&reach)
	check("confined", []uint32{9}, []uint32{7, 9}, &firewall.Confined{User: 7, Reach: reach, TUN: "tun0", AroundTunnel: true})
	if err := users.Pass(t.Context(), 9, true, log); err != nil {
		t.Fatal(err)
	}
	check("a program's user renewed", []uint32{9}, []uint32{7, 9}, &firewall.Confined{User: 7, Reach: reach, TUN: "tun0", AroundTunnel: true})
	confine(nil)
	check("let go of", []uint32{9}, []uint32{9}, nil)
	around = false // the overlay alone is routed
	confine(&reach)
	if len(last.users) != 0 || last.confined == nil || last.confined.AroundTunnel {
		t.Errorf("with the overlay alone routed: let out %v, confined %+v", last.users, last.confined)
	}
	confine(nil)
	if last.confined != nil {
		t.Errorf("still confined: %+v", last.confined)
	}
}
