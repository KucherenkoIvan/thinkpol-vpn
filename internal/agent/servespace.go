package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync/atomic"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/servers"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// ServeSpace is one space's data plane in its worker. A worker has no
// device adapters: whatever its section says, it never touches the host's route
// table or resolver configuration.
func ServeSpace(log *slog.Logger, h WorkerHost) worker.Serve {
	// Which isolation, only the supervisor knows; here it only means closed off.
	return serveSpace(log, DataPlane{On: h, report: &report{isolation: supervisor.IsolationSupervisor}})
}

// serveSpace keeps base's On and private fields; the rest comes from the supervisor.
func serveSpace(log *slog.Logger, base DataPlane) worker.Serve {
	return func(ctx context.Context, s worker.Session) error {
		first, m, err := firstConfig(ctx, s)
		if err != nil || m == nil {
			return err
		}
		var memory p2p.Memory
		if s.Kept != nil {
			memory = s.Kept
		}
		ways := engine.NewWorkerP2P(first.Keys.WireGuard, log, nostrBoard, s.AllowP2P, memory)
		reg, err := base.On.Transports(TransportOptions{Options: first.TransportOptions, P2P: ways.Transport(), Log: log})
		if err != nil {
			return err
		}
		seeds := s.Seeds
		if seeds == nil {
			seeds = worker.NewSeeds()
		}
		retainSeeds(seeds, m)

		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var badConfig atomic.Pointer[error]
		maps := make(chan []byte, 1)
		// The supervisor recomputes the upstreams for every map. A resolver
		// started later gets the latest from the data plane itself, so a map
		// that stops and starts it doesn't bring the first config's back. An
		// uplink change alone re-runs nothing here.
		ups := newUpstreamChanges(first.DNSUpstreams)
		go func() {
			if err := followConfigs(ctx, s, first, seeds, maps, ups.offer); err != nil {
				badConfig.Store(&err)
				cancel()
			}
		}()
		var counters atomic.Pointer[ipc.SharedCounters]
		go followCounters(ctx, s, &counters)

		go answerReports(ctx, s, base.report, log)
		go followProblems(ctx, s, base.report, log)
		go followPrograms(ctx, s.Programs, attachedPrograms{reg}, log)

		dp := workerDataPlane(base, first, log, seeds, s.HandMap, ways)
		if dp.Member, err = newMembership(m, first.Keys, true, first.Allowed); err != nil {
			return err
		}
		dp.Maps, dp.Registry = maps, reg
		dp.Inbound = programInbound{SharedInbound(ctx, reg, s.Listeners), reg}
		dp.NewUpstreams = ups.changed
		// The space's own figures only.
		dp.StatusAttrs = func() []any { return sharedAttrs(s, counters.Load()) }
		go base.report.keepTelemetry(ctx, dp.Blobs.KeepRecord, log)
		err = dp.run(ctx)
		if bad := badConfig.Load(); bad != nil {
			return *bad
		}
		return err
	}
}

// upstreamChanges passes a list on only when it differs from the last one passed,
// the first config's to begin with.
type upstreamChanges struct {
	last    []netip.AddrPort
	changed chan []netip.AddrPort
}

func newUpstreamChanges(first []netip.AddrPort) *upstreamChanges {
	return &upstreamChanges{last: first, changed: make(chan []netip.AddrPort, 1)}
}

// offer is called by one goroutine only.
func (u *upstreamChanges) offer(c servers.WorkerConfig) {
	if slices.Equal(c.DNSUpstreams, u.last) {
		return
	}
	u.last = c.DNSUpstreams
	select {
	case <-u.changed:
	default:
	}
	u.changed <- c.DNSUpstreams
}

// firstConfig returns a nil map with no error when ctx ended first.
func firstConfig(ctx context.Context, s worker.Session) (servers.WorkerConfig, *netmap.Map, error) {
	var first servers.WorkerConfig
	select {
	case <-ctx.Done():
		return first, nil, nil
	case b, ok := <-s.Config:
		if !ok {
			return first, nil, errors.New("the supervisor sent no config")
		}
		c, err := servers.DecodeWorkerConfig(b)
		if err != nil {
			return first, nil, err
		}
		first = c
	}
	if first.Trust.SpaceID != s.Space {
		return first, nil, fmt.Errorf("config for space %v sent to the worker of space %v", first.Trust.SpaceID, s.Space)
	}
	m, err := netmap.Verify(first.Map, first.Trust)
	if err != nil {
		return first, nil, fmt.Errorf("the supervisor's map: %w", err)
	}
	return first, m, nil
}

// followConfigs passes each later config to forward and its map to maps. A config
// that doesn't decode, or changes the worker's keys or trust, is its error.
func followConfigs(ctx context.Context, s worker.Session, first servers.WorkerConfig, seeds *worker.Seeds, maps chan []byte, forward func(servers.WorkerConfig)) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case b, ok := <-s.Config:
			if !ok {
				return nil
			}
			c, err := servers.DecodeWorkerConfig(b)
			if err == nil && !c.SameNode(first) {
				err = errors.New("the supervisor changed the worker's keys or trust")
			}
			if err != nil {
				return err
			}
			forward(c)
			// The seeds the new map names came ahead of this config.
			if next, err := netmap.Verify(c.Map, first.Trust); err == nil {
				retainSeeds(seeds, next)
			}
			select {
			case <-maps:
			default:
			}
			maps <- c.Map
		}
	}
}

func followPrograms(ctx context.Context, programs <-chan worker.Program, a attachedPrograms, log *slog.Logger) {
	for {
		select {
		case <-ctx.Done():
			return
		case p := <-programs:
			if p.Conn == nil {
				a.programDown(p.Transport, errors.New(p.Why))
				continue
			}
			if err := a.transport(p.Transport).Attach(ctx, p.Conn); err != nil {
				log.Warn("a transport's program doesn't serve this space", "transport", p.Transport, "err", err)
				a.programDown(p.Transport, err)
			}
		}
	}
}

func followCounters(ctx context.Context, s worker.Session, counters *atomic.Pointer[ipc.SharedCounters]) {
	for {
		select {
		case <-ctx.Done():
			return
		case c, ok := <-s.SharedCounters:
			if !ok {
				return
			}
			counters.Store(&c)
		}
	}
}

func sharedAttrs(s worker.Session, counters *ipc.SharedCounters) []any {
	var attrs []any
	if s.SharedDrops != nil {
		d := s.SharedDrops()
		attrs = append(attrs, "shared_queue_full", d.QueueFull, "shared_unknown_listener", d.UnknownListener)
	}
	if counters != nil {
		attrs = append(attrs, "shared", *counters)
	}
	return attrs
}

func workerDataPlane(base DataPlane, first servers.WorkerConfig, log *slog.Logger, seeds *worker.Seeds, takeMap func([]byte) error, ways *engine.P2P) DataPlane {
	dp := base
	dp.Device = nil
	dp.Keys = first.Keys
	dp.Interface, dp.Log = first.Interface, log
	dp.LossRedial, dp.Defaults = first.LossRedial, first.Defaults
	bo := base.tuning.blobOptions
	bo.Store, bo.Log, bo.Limits.MaxHeld = seedStore{seeds}, log, blobs.ServerMaxHeldSize
	bo.TakeMap = takeMap
	bo.Answers = []blobs.Answer{blobs.AnswerBlobs, blobs.AnswerMaps, blobs.AnswerNews(base.report.telemetryNow), blobs.AnswerP2P(ways.AnswerAsked)}
	dp.P2P = ways
	dp.Blobs, dp.Worker = blobs.NewOnNet(bo, base.On.BlobNet), true
	dp.DNS, dp.Upstreams, dp.EgressInterface = first.DNS, first.DNSUpstreams, first.EgressInterface
	dp.Conn = domain.NewConnection(true, false) // a worker's: always meant to be up
	return dp
}

func retainSeeds(seeds *worker.Seeds, m *netmap.Map) {
	listed := map[[32]byte]bool{}
	for _, ref := range m.Header().Blobs {
		listed[ref.SHA256] = true
	}
	seeds.Retain(func(sha [32]byte) bool { return listed[sha] })
}
