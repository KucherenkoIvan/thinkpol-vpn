//go:build linux && !android

package worker

import (
	"context"
	"errors"
	"net/netip"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
)

// directs are the worker's requests for direct ways (Session.AllowDirect).
type directs struct {
	control *ipc.Conn

	mu      sync.Mutex
	last    uint64
	waiting map[uint64]chan string
}

func (d *directs) send(m ipc.Direct) error {
	msg, err := ipc.DirectMessage(m)
	if err != nil {
		return err
	}
	return d.control.Send(msg)
}

func (d *directs) allow(ctx context.Context, from uint16, to []netip.AddrPort) (func(), error) {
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
	if err := d.send(ipc.Direct{ID: id, From: from, To: to}); err != nil {
		return nil, err
	}
	release := sync.OnceFunc(func() { _ = d.send(ipc.Direct{ID: id}) })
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

func (d *directs) answered(a ipc.Direct) {
	d.mu.Lock()
	answer := d.waiting[a.ID]
	delete(d.waiting, a.ID)
	d.mu.Unlock()
	if answer != nil {
		answer <- a.Why
	}
}
