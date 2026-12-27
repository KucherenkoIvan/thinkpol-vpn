//go:build linux && !android

package worker

import (
	"context"
	"errors"
	"net/netip"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
)

// directs are the worker's requests for p2p links (Session.AllowP2P).
type p2pAsks struct {
	control *ipc.Conn

	mu      sync.Mutex
	last    uint64
	waiting map[uint64]chan string
}

func (d *p2pAsks) send(m ipc.P2P) error {
	msg, err := ipc.P2PMessage(m)
	if err != nil {
		return err
	}
	return d.control.Send(msg)
}

func (d *p2pAsks) allow(ctx context.Context, from uint16, to []netip.AddrPort) (func(), error) {
	if len(to) == 0 {
		return func() {}, nil
	}
	answer := make(chan string, 1)
	d.mu.Lock()
	d.last++
	id := d.last
	d.waiting[id] = answer
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.waiting, id)
		d.mu.Unlock()
	}()
	if err := d.send(ipc.P2P{ID: id, From: from, To: to}); err != nil {
		return nil, err
	}
	release := sync.OnceFunc(func() { _ = d.send(ipc.P2P{ID: id}) })
	select {
	case why := <-answer:
		if why != "" {
			return nil, errors.New(why)
		}
		return release, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

func (d *p2pAsks) answered(a ipc.P2P) {
	d.mu.Lock()
	answer := d.waiting[a.ID]
	delete(d.waiting, a.ID)
	d.mu.Unlock()
	if answer != nil {
		answer <- a.Why
	}
}
