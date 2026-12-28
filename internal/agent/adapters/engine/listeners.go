package engine

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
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
	// Stop comes once the listeners are closed and the data plane is; Listeners may
	// follow, for the next one.
	Stop()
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

func (directInbound) Stop() {}

type listenerSet struct {
	peers      func(transport string) transport.Peers
	serve      func(transport string, l transport.Listener) error
	log        *slog.Logger
	retryAfter time.Duration
	// ended is signalled when a listener's Serve returned on its own.
	ended   chan struct{}
	serving map[string]*served
	// retryAt has the listeners that failed to open or stopped on their own.
	retryAt map[string]time.Time
}

type served struct {
	l      transport.Listener
	log    *slog.Logger
	closed atomic.Bool // by the set
	// failed is set, before done closes, when Serve ended on its own.
	failed bool
	done   chan struct{}
}

func newListenerSet(engine *dataplane.Engine, log *slog.Logger, retryAfter time.Duration) *listenerSet {
	return &listenerSet{
		peers: engine.Inbound, serve: engine.Serve, log: log, retryAfter: retryAfter,
		ended: make(chan struct{}, 1), serving: map[string]*served{}, retryAt: map[string]time.Time{},
	}
}

func (ls *listenerSet) reconcile(ctx context.Context, want []Listener) {
	now := time.Now()
	keep := make(map[string]bool, len(want))
	for _, l := range want {
		keep[l.Key] = true
	}
	for key, s := range ls.serving {
		if isClosed(s.done) {
			delete(ls.serving, key)
			if s.failed {
				ls.retryAt[key] = now.Add(ls.retryAfter)
			}
			continue
		}
		if !keep[key] {
			s.closed.Store(true)
			_ = s.l.Close()
			<-s.done
			delete(ls.serving, key)
			s.log.Info("listener closed")
		}
	}
	for key := range ls.retryAt {
		if !keep[key] {
			delete(ls.retryAt, key)
		}
	}
	for _, l := range want {
		if ls.serving[l.Key] != nil || isClosed(l.Done) {
			continue
		}
		if at, ok := ls.retryAt[l.Key]; ok && now.Before(at) {
			continue
		}
		log := ls.log.With("transport", l.Transport, "address", l.Address)
		lst, err := l.Open(ctx, ls.peers(l.Transport))
		if err != nil {
			ls.retryAt[l.Key] = now.Add(ls.retryAfter)
			log.Warn("opening a listener failed, retrying", "in", ls.retryAfter, "err", err)
			continue
		}
		delete(ls.retryAt, l.Key)
		s := &served{l: lst, log: log, done: make(chan struct{})}
		ls.serving[l.Key] = s
		log.Info("listening")
		go func() {
			err := ls.serve(l.Transport, lst)
			// Decide, then mark done, then signal: reconcile sees a stopped
			// listener only once done is closed.
			s.failed = !s.closed.Load() && !isClosed(l.Done)
			if s.failed {
				log.Warn("listener stopped, reopening", "in", ls.retryAfter, "err", err)
			}
			close(s.done)
			if s.failed {
				select {
				case ls.ended <- struct{}{}:
				default:
				}
			}
		}()
	}
}

func (ls *listenerSet) nextRetry() (time.Time, bool) {
	var at time.Time
	for _, t := range ls.retryAt {
		if at.IsZero() || t.Before(at) {
			at = t
		}
	}
	return at, !at.IsZero()
}

func isClosed(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (ls *listenerSet) closeAll() {
	for _, s := range ls.serving {
		s.closed.Store(true)
		_ = s.l.Close()
	}
}

// wait must follow the engine's Close, which ends every Serve.
func (ls *listenerSet) wait() {
	for key, s := range ls.serving {
		<-s.done
		delete(ls.serving, key)
	}
}
