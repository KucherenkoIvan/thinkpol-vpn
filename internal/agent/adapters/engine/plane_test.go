package engine

import (
	"context"
	"net/netip"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func TestTheEngineTakesTheLinksSettings(t *testing.T) {
	redial := map[string]path.LossRedial{"reality": {Off: true, MinWait: 5 * time.Minute, MaxPerHour: 2}}
	r := New(DataPlane{LossRedial: redial, Network: &upstreamsNetwork{}})
	r.Use(domain.Settings{RedialInterval: time.Minute, Links: map[string]netmap.LinkTiming{
		"reality": {WakeupLimit: new(8 * time.Second), IdleCheck: &netmap.IdleCheck{Min: time.Minute, Max: 2 * time.Minute}},
		"udp":     {IdleCheck: &netmap.IdleCheck{Min: time.Second, Max: 5 * time.Second}}}})
	got := r.engineConfig(startPorts{}, nil).Path
	want := map[string]path.LinkOptions{
		"reality": {WakeupLimit: new(8 * time.Second), IdleCheck: &path.Range{Min: time.Minute, Max: 2 * time.Minute}, LossRedial: redial["reality"]},
		"udp":     {IdleCheck: &path.Range{Min: time.Second, Max: 5 * time.Second}}}
	if !reflect.DeepEqual(got.Links, want) || got.RedialInterval != time.Minute {
		t.Fatalf("link options %+v, redial interval %v", got.Links, got.RedialInterval)
	}
}

// Another uplink may reach other resolvers only: the running one gets the later list, and so
// does the one that a later start opens.
func TestAWorkersResolverGetsALaterConfigsUpstreams(t *testing.T) {
	news, network := make(chan []netip.AddrPort), &upstreamsNetwork{}
	r := New(DataPlane{Worker: true, DNS: true, Member: new(domain.Membership), Conn: domain.NewConnection(true, false), Inbound: DirectInbound(nil),
		Network: network, View: noView{}, Upstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}, NewUpstreams: news})
	r.commands = noCommands{}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.loop(ctx) }()
	later := []netip.AddrPort{netip.MustParseAddrPort("198.51.100.53:53")}
	news <- later
	cancel()
	<-done
	if !slices.Equal(network.upstreams, later) || !slices.Equal(r.dp.Upstreams, later) {
		t.Errorf("the resolver asks %v, and after another start %v, want %v", network.upstreams, r.dp.Upstreams, later)
	}
}

type upstreamsNetwork struct {
	Network
	upstreams []netip.AddrPort
}

func (n *upstreamsNetwork) SetUpstreams(ups []netip.AddrPort) { n.upstreams = ups }
func (*upstreamsNetwork) RetryAt() time.Time                  { return time.Time{} }
func (*upstreamsNetwork) CarriesDirect() bool                 { return false }
func (*upstreamsNetwork) Names() func() ports.Names           { return nil }

type noView struct{ View }

func (noView) Show(Shown) {}

type noCommands struct{ Commands }

func (noCommands) FollowKillSwitch(context.Context) {}
