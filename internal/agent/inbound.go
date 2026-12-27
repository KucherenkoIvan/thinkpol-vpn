package agent

import (
	"context"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Inbound is where a data plane's listeners come from: the node's own sockets on
// a device, the supervisor's shared listeners in a server's worker.
type Inbound interface {
	Listeners(s netmap.Section) []Listener
	// Changed is signalled when Listeners would list something else for
	// the same section; nil when only the section changes them.
	Changed() <-chan struct{}
}

type Listener struct {
	// Key: a listener with the same key keeps running across changes, one
	// whose key went is closed. It has the settings, secrets included: never log it.
	Key       string
	Transport string
	Address   string // for the log; "" for none
	Open      func(ctx context.Context, peers transport.Peers) (transport.Listener, error)
	// Done, if not nil, is closed once the listener is gone for good.
	Done <-chan struct{}
}

// DirectInbound opens the section's listeners on the node's own sockets.
func DirectInbound(reg *transport.Registry) Inbound { return directInbound{reg} }

type directInbound struct{ reg *transport.Registry }

func (d directInbound) Listeners(s netmap.Section) []Listener {
	out := make([]Listener, 0, len(s.Node.Listeners))
	for _, l := range s.Node.Listeners {
		cfg := transport.ListenConfig{Address: netmap.AddrPortString(l.Address), Settings: l.Settings}
		out = append(out, Listener{
			Key:       l.Transport + " " + cfg.Address + " " + hex.EncodeToString(l.Settings),
			Transport: l.Transport,
			Address:   cfg.Address,
			Open: func(ctx context.Context, peers transport.Peers) (transport.Listener, error) {
				t, ok := d.reg.Get(l.Transport)
				if !ok {
					return nil, fmt.Errorf("unknown transport %q", l.Transport)
				}
				return t.Listen(ctx, cfg, transport.Admission{Peers: peers})
			},
		})
	}
	return out
}

func (directInbound) Changed() <-chan struct{} { return nil }

// SharedInbound ignores the worker's section: only the node owner's listeners are
// opened, by the supervisor.
func SharedInbound(ctx context.Context, reg *transport.Registry, updates <-chan []worker.SharedListener) Inbound {
	s := &sharedInbound{reg: reg, changed: make(chan struct{}, 1)}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ls, ok := <-updates:
				if !ok {
					return
				}
				s.mu.Lock()
				s.current = ls
				s.mu.Unlock()
				select {
				case s.changed <- struct{}{}:
				default:
				}
			}
		}
	}()
	return s
}

// programInbound adds to a server's shared listeners the section's on programs, which
// open their own sockets: one that can't is retried alone.
type programInbound struct {
	Inbound
	reg *transport.Registry
}

func (p programInbound) Listeners(s netmap.Section) []Listener {
	own := slices.DeleteFunc(DirectInbound(p.reg).Listeners(s), func(l Listener) bool { return !isProgram(p.reg, l.Transport) })
	return append(p.Inbound.Listeners(s), own...)
}

type sharedInbound struct {
	reg     *transport.Registry
	changed chan struct{}

	mu      sync.Mutex
	current []worker.SharedListener
}

func (s *sharedInbound) Listeners(netmap.Section) []Listener {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Listener, 0, len(s.current))
	for _, l := range s.current {
		out = append(out, Listener{
			Key:       "shared " + strconv.FormatUint(uint64(l.ID), 10),
			Transport: l.Transport,
			Address:   l.Address,
			Open: func(_ context.Context, peers transport.Peers) (transport.Listener, error) {
				return l.Listen(s.reg, transport.Admission{Peers: peers})
			},
			Done: l.Done,
		})
	}
	return out
}

func (s *sharedInbound) Changed() <-chan struct{} { return s.changed }
