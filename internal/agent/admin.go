package agent

import (
	"context"
	"errors"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// ErrUnknownNode is an id that isn't in the node's map.
var ErrUnknownNode = errors.New("agent: no such node in the map")

// HandInMap takes a map as one a peer handed over (checked, saved, and found by the
// watcher), and returns its version. netmap.ErrNotNewer and [ErrMapRefused] are
// refusals; the map the node has is none.
func (n *Node) HandInMap(envelope []byte) (uint64, error) {
	m, err := n.watcher.take(envelope)
	if err != nil {
		return 0, err
	}
	return m.Header().Version, nil
}

// WatchServers calls got, one call at a time, with each server's news when it first
// comes and each time it changes, until ctx ends or got fails. A server that
// doesn't answer is asked on.
func (n *Node) WatchServers(ctx context.Context, servers []netmap.NodeID, got func(netmap.NodeID, blobs.ServerNews) error) error {
	if n.Mode() == ModeServer {
		return ErrServerMode
	}
	known := map[netmap.NodeID]bool{}
	if section, err := openSection(n.watcher.current(), n.state.Keys); err == nil {
		for _, p := range section.Peers {
			known[p.ID] = true
		}
	}
	for _, id := range servers {
		if !known[id] {
			return ErrUnknownNode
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
			n.blobs.WatchServer(ctx, id, func(news blobs.ServerNews) {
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
