package host

import (
	"context"
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
)

// JoiningNetwork is the network of a machine in no space. Follow is called once more or less
// than before has to pass its kill switch: a way to the server, or the tunnel to the first map.
type JoiningNetwork struct {
	*Network
	Follow func(ctx context.Context)
}

func (n JoiningNetwork) RouteTo(ctx context.Context, server netip.Addr) (forget func(), err error) {
	forget, err = n.Network.RouteTo(ctx, server)
	if err != nil {
		return nil, err
	}
	n.Follow(ctx)
	return func() { forget(); n.Follow(context.WithoutCancel(ctx)) }, nil
}

func (n JoiningNetwork) Learn(ctx context.Context, ways []learned.Way) {
	n.Network.Learn(ctx, ways)
	n.Follow(ctx)
}

func (n JoiningNetwork) OpenRoutes() (dataplane.RouteTable, error) {
	rt, err := n.Network.OpenRoutes()
	if err != nil || rt == nil {
		return rt, err
	}
	return joiningRoutes{rt, n.Follow}, nil
}

type joiningRoutes struct {
	dataplane.RouteTable
	follow func(ctx context.Context)
}

func (r joiningRoutes) Enforce(ctx context.Context, w dataplane.RouteTableWant) error {
	err := r.RouteTable.Enforce(ctx, w)
	r.follow(ctx)
	return err
}

func (r joiningRoutes) Close() error {
	err := r.RouteTable.Close()
	r.follow(context.Background())
	return err
}
