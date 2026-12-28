package agent

import (
	"context"
	"slices"
	"strconv"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// SharedInbound ignores the worker's section: only the node owner's listeners are
// opened, by the supervisor.
func SharedInbound(ctx context.Context, reg *transport.Registry, updates <-chan []worker.SharedListener) engine.Inbound {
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
	engine.Inbound
	reg *transport.Registry
}

func (p programInbound) Listeners(s netmap.Section) []engine.Listener {
	own := slices.DeleteFunc(engine.DirectInbound(p.reg).Listeners(s), func(l engine.Listener) bool { return !p.reg.SelfRouted(l.Transport) })
	return append(p.Inbound.Listeners(s), own...)
}

// withIngress is a device's: config.json's word on ingress is above the map's listeners.
type withIngress struct{ engine.Inbound }

func (w withIngress) Listeners(s netmap.Section) []engine.Listener {
	if !s.Node.Ingress {
		s.Node.Listeners = nil
	}
	return w.Inbound.Listeners(s)
}

type sharedInbound struct {
	reg     *transport.Registry
	changed chan struct{}

	mu      sync.Mutex
	current []worker.SharedListener
}

func (s *sharedInbound) Listeners(netmap.Section) []engine.Listener {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sharedListeners(s.reg, s.current)
}

func sharedListeners(reg *transport.Registry, ls []worker.SharedListener) []engine.Listener {
	out := make([]engine.Listener, 0, len(ls))
	for _, l := range ls {
		out = append(out, engine.Listener{
			Key:       "shared " + strconv.FormatUint(uint64(l.ID), 10),
			Transport: l.Transport,
			Address:   l.Address,
			Open: func(_ context.Context, peers transport.Peers) (transport.Listener, error) {
				return l.Listen(reg, transport.Admission{Peers: peers})
			},
			Done: l.Done,
		})
	}
	return out
}

func (s *sharedInbound) Changed() <-chan struct{} { return s.changed }

func (s *sharedInbound) Stop() {}
