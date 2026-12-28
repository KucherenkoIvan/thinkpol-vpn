package path

import "context"

// network is the one the machine is on; its context ends with it.
type network struct {
	context.Context
	end    context.CancelFunc
	online bool
}

func (n *Node) newNetwork(online bool) *network {
	ctx, end := context.WithCancel(n.ctx)
	return &network{ctx, end, online}
}

// Moved says that the machine is on another network than before, or on none (online false).
// What it dialed over the last one is closed, and dialed anew at once or as soon as there is
// a network. Suspended links stay suspended.
func (n *Node) Moved(online bool) {
	old := n.network.Swap(n.newNetwork(online))
	links := n.allLinks() // before a loop hears of it and dials: that link is to stay
	old.end()
	loops := *n.loops.Load()
	for _, l := range links {
		if loops[l.nb.id] != nil {
			n.spawn(func() { l.close(networkChanged, nil) })
		}
	}
	n.checkRested()
}

const networkChanged = "the machine is on another network"

// online waits for a network; false once the loop is stopped.
func (d *dialLoop) online() bool {
	for d.ctx.Err() == nil {
		on := d.node.network.Load()
		if on.online {
			return true
		}
		d.notDialed()
		select {
		case <-d.ctx.Done():
		case <-on.Done():
		}
	}
	return false
}
