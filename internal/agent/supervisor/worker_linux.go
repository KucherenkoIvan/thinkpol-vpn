//go:build linux && !android

package supervisor

import (
	"context"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/logring"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type worker struct {
	space            netmap.SpaceID
	slot             int
	link             string
	transit          transit
	uid              uint32
	inbound          map[string][]transport.PeerLink // under Supervisor.mu
	output           *logring.Ring
	cg               *cgroup // nil when cgroups are unavailable
	ctx              context.Context
	cancel           context.CancelFunc
	done             chan struct{} // closed once stopped and cleaned up
	notify           chan struct{} // config changed; coalesced
	listenersChanged chan struct{}
	gateChanged      chan struct{}
	egressChanged    chan struct{}
	programsChanged  chan struct{}
	reportWanted     chan struct{}
	problemsChanged  chan struct{}

	mu             sync.Mutex
	config         []byte
	egress         EgressGrant
	dials          []Dial
	networks       []netip.Prefix
	grants         *learned.Grants // the running process's
	seeds          func() [][]byte
	pid            int
	ready          bool
	starts         int
	startedAt      time.Time
	readyAt        time.Time
	nextStart      time.Time
	lastExit       string
	lastExitReason ExitReason
	reportAsk      *reportAsk
	problems       []byte
}

func (s *Supervisor) newWorker(sp Space, slot int) *worker {
	ctx, cancel := context.WithCancel(context.Background())
	w := &worker{
		space:    sp.ID,
		slot:     slot,
		uid:      s.opts.UIDBase + uint32(slot),
		egress:   sp.Egress,
		dials:    slices.Clone(sp.Dials),
		networks: sp.Networks,
		inbound:  sp.Inbound,
		config:   sp.Config,
		seeds:    sp.Seeds,
		output:   logring.New(s.opts.OutputBytes),
		ctx:      ctx,
		cancel:   cancel,
		done:     make(chan struct{}),
		notify:   make(chan struct{}, 1),

		listenersChanged: make(chan struct{}, 1),
		gateChanged:      make(chan struct{}, 1),
		egressChanged:    make(chan struct{}, 1),
		programsChanged:  make(chan struct{}, 1),
		reportWanted:     make(chan struct{}, 1),
		problemsChanged:  make(chan struct{}, 1),
	}
	s.iso.place(w)
	return w
}

func (w *worker) setConfig(config []byte, seeds func() [][]byte, networks []netip.Prefix) {
	w.mu.Lock()
	same := string(w.config) == string(config)
	w.config, w.seeds, w.networks = config, seeds, networks
	w.mu.Unlock()
	if !same {
		signal(w.notify)
	}
}

// setEgress doesn't wake the worker: apply does, once the root's tables follow.
func (w *worker) setEgress(e EgressGrant, dials []Dial) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.egress, w.dials = e, slices.Clone(dials)
}

func (w *worker) egressRules() (EgressGrant, []Dial) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.egress, slices.Clone(w.dials)
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (w *worker) currentSeeds() func() [][]byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seeds
}

func (w *worker) currentConfig() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.config
}

func (w *worker) info() WorkerInfo {
	w.mu.Lock()
	defer w.mu.Unlock()
	return WorkerInfo{
		Space:          w.space,
		Link:           w.link,
		RootAddrs:      slices.Clone(w.transit.root[:]),
		SpaceAddrs:     slices.Clone(w.transit.space[:]),
		UID:            w.uid,
		PID:            w.pid,
		Ready:          w.ready,
		Starts:         w.starts,
		StartedAt:      w.startedAt,
		ReadyAt:        w.readyAt,
		NextStart:      w.nextStart,
		LastExit:       w.lastExit,
		LastExitReason: w.lastExitReason,
		OutputDropped:  w.output.Dropped(),
	}
}
