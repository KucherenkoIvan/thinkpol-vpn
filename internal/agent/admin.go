package agent

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// HandInMap takes a map as one a peer handed over (checked, saved, and found by the
// watcher), and returns its version. [domain.ErrMapNotNewer] and [domain.ErrMapRefused] are
// refusals; the map the node has is none.
func (n *Node) HandInMap(envelope []byte) (uint64, error) {
	m, err := n.watcher.take(envelope)
	switch {
	case errors.Is(err, errForeignMap) && n.ofOther(n.Spaces, envelope):
		return 0, domain.ErrSpaceNotActive
	case err != nil:
		return 0, err
	}
	return m.Header().Version, nil
}

// ofOther is whether a space that isn't active signed envelope.
func (n *common) ofOther(in *usecases.SpaceCommands, envelope []byte) bool {
	return slices.ContainsFunc(in.Others(), func(s domain.Space) bool {
		trust, err := n.cfg.folder().Other(s.ID).Trust()
		if err == nil {
			_, err = netmap.Verify(envelope, trust)
		}
		return err == nil
	})
}

// WatchServers calls got, one call at a time, with each server's news when it first
// comes and each time it changes, until ctx ends or got fails. A server that
// doesn't answer is asked on. This node may be among them.
func (n *Node) WatchServers(ctx context.Context, servers []netmap.NodeID, got func(netmap.NodeID, blobs.ServerNews) error) error {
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
			watch := func(got func(blobs.ServerNews)) { n.blobs.WatchServer(ctx, id, got) }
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
