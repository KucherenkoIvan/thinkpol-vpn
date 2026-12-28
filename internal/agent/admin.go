package agent

import (
	"context"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// HandInMap takes a map as one a peer handed over (checked, saved, and found by the
// watcher), and returns its version. [domain.ErrMapNotNewer] and [domain.ErrMapRefused] are
// refusals; the map the node has is none.
func (n *Node) HandInMap(envelope []byte) (uint64, error) {
	if n.Spaces.Others().Find(netmap.SpaceOf(envelope)) != nil {
		return 0, domain.ErrSpaceNotActive
	}
	m, err := n.watcher.take(envelope)
	if err != nil {
		return 0, err
	}
	return m.Header().Version, nil
}

// WatchServers calls got, one call at a time, with each server's news when it first
// comes and each time it changes, until ctx ends or got fails. A server that
// doesn't answer is asked on. With now each also says every 10 s how it is. This node may
// be among them, but only its status says how it is now.
func (n *Node) WatchServers(ctx context.Context, servers []netmap.NodeID, now bool, got func(netmap.NodeID, blobs.ServerNews) error) error {
	if n.closedOff() {
		return domain.ErrClosedOff
	}
	if len(servers) == 0 {
		return domain.ErrUnknownNode
	}
	known := map[netmap.NodeID]bool{n.state.Keys.ID: true}
	if section, err := domain.OpenSection(n.watcher.current(), n.state.Keys.Map, n.state.Keys.ID); err == nil {
		for _, p := range section.Peers {
			known[p.ID] = true
		}
	}
	for _, id := range servers {
		if !known[id] {
			return domain.ErrUnknownNode
		}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var one sync.Mutex
	var watches sync.WaitGroup
	for _, id := range servers {
		if !known[id] {
			continue // named twice
		}
		known[id] = false
		watches.Go(func() {
			watch := func(got func(blobs.ServerNews)) { n.blobs.WatchServer(ctx, id, now, got) }
			if id == n.state.Keys.ID {
				watch = func(got func(blobs.ServerNews)) { n.blobs.WatchOwn(ctx, got) }
			}
			watch(func(news blobs.ServerNews) {
				one.Lock()
				defer one.Unlock()
				if ctx.Err() != nil {
					return
				}
				if err := got(id, news); err != nil {
					cancel(err)
				}
			})
		})
	}
	watches.Wait()
	return context.Cause(ctx)
}
