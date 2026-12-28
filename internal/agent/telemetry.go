package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	"github.com/KucherenkoIvan/thinkpol-vpn/telemetry"
)

const (
	// A change is recorded tellAfter later, or up to tellWithin more at random, with
	// whatever else has changed by then.
	tellAfter  = 5 * time.Second
	tellWithin = 25 * time.Second
	// lookEvery is how often a supervisor looks for a problem that nothing announces.
	lookEvery = 10 * time.Second
)

// keepTelemetry has keep hold a sealed record of the node each time a link of its or a
// problem comes or goes, until ctx ends. It does nothing while the map names nobody who
// may read them.
func (p *report) keepTelemetry(ctx context.Context, keep func(sealed []byte), log *slog.Logger) {
	changed := p.changes()
	var told telemetry.Record // no more than differ needs: a node keeps no readable record
	var toldTo netmap.NodePublicKey
	for ctx.Err() == nil {
		r, app := p.telemetry(false)
		if !app.IsZero() && (app != toldTo || differ(told, r)) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(tellAfter + rand.N(tellWithin)):
			}
			if r, app = p.telemetry(false); app.IsZero() {
				continue
			}
			if sealed, err := r.Seal(app); err != nil {
				log.Warn("sealing the node's telemetry", "err", err)
			} else {
				keep(sealed)
			}
			told, toldTo = telemetry.Record{Problems: r.Problems}, app
			for _, l := range r.Links {
				told.Links = append(told.Links, telemetry.Link{Neighbor: l.Neighbor, State: l.State})
			}
			continue
		}
		select {
		case <-ctx.Done():
		case <-changed:
		}
	}
}

// differ: a link came up or went down, or a problem began or ended. One that was
// suspended, or that the map no longer has, did neither.
func differ(told, now telemetry.Record) bool {
	if !slices.Equal(told.Problems, now.Problems) {
		return true
	}
	was := map[netmap.NodeID]telemetry.State{}
	for _, l := range told.Links {
		was[l.Neighbor] = l.State
	}
	for _, l := range now.Links {
		before := was[l.Neighbor]
		if delete(was, l.Neighbor); (l.State == telemetry.Down) != (before == telemetry.Down) || before == 0 && l.State == telemetry.Up {
			return true
		}
	}
	for _, before := range was {
		if before == telemetry.Down {
			return true
		}
	}
	return false
}

// telemetryNow is a sealed record with figures, nil where the node keeps no telemetry.
func (p *report) telemetryNow() []byte {
	r, app := p.telemetry(true)
	if app.IsZero() {
		return nil
	}
	sealed, _ := r.Seal(app) // nil on an error
	return sealed
}

// telemetry is how the node is, for the one with the key, which is zero if nobody is to know.
func (p *report) telemetry(figures bool) (telemetry.Record, netmap.NodePublicKey) {
	p.mu.Lock()
	defer p.mu.Unlock()
	section := p.inUse()
	if section.TelemetryKey.IsZero() {
		return telemetry.Record{}, netmap.NodePublicKey{}
	}
	st := p.statusWith(nil)
	r := telemetry.Record{Node: section.Node.ID, At: time.Now(), Problems: slices.Clone(p.machineProblems)}
	for _, problem := range st.Health().Problems {
		r.Problems = append(r.Problems, string(problem))
	}
	slices.Sort(r.Problems)
	r.Problems = slices.Compact(r.Problems)
	if st.DataPlane != nil {
		r.Links = linksTelemetry(st.DataPlane.Neighbors, figures)
	}
	return r, section.TelemetryKey
}

func linksTelemetry(neighbors []path.NeighborStatus, figures bool) (out []telemetry.Link) {
	for _, n := range neighbors {
		if n.State != path.NeverUsed { // a record has no word for it
			out = append(out, linkTelemetry(n, figures))
		}
	}
	return out
}

func linkTelemetry(n path.NeighborStatus, figures bool) telemetry.Link {
	l := telemetry.Link{Neighbor: netmap.NodeID(n.Node), State: telemetry.Down, Since: n.DownSince, LastFailure: string(n.LastFailure)}
	switch n.State {
	case path.Up:
		l.State, l.Since = telemetry.Up, n.UpSince
	case path.Suspended, path.Connecting: // so a link that wakes is no change
		l.State, l.Since = telemetry.Suspended, time.Time{}
	}
	i := slices.IndexFunc(n.Links, func(l path.LinkStatus) bool { return l.Active })
	if i < 0 {
		return l
	}
	l.Transport = n.Links[i].Transport
	if figures {
		l.Figures = &telemetry.Figures{RoundTrip: n.Links[i].RTT, BytesIn: n.Links[i].BytesIn, BytesOut: n.Links[i].BytesOut}
	}
	return l
}

// tellWorker keeps the worker of the node owner's space told of what only the supervisor
// knows is wrong with the server. No other space's worker hears of it.
func (p *report) tellWorker(ctx context.Context, own netmap.SpaceID, tell func(problems []byte)) {
	changed := p.changes()
	for ctx.Err() == nil {
		var look <-chan time.Time
		if problems, wanted := p.serverHealth(own); wanted {
			if b, err := json.Marshal(problems); err == nil {
				tell(b)
			}
			look = time.After(lookEvery)
		}
		select {
		case <-ctx.Done():
		case <-changed:
		case <-look:
		}
	}
}

// serverHealth's wanted: the map says who may know. A worker that isn't ready is left out:
// the one that is told runs by then.
func (p *report) serverHealth(own netmap.SpaceID) (problems []Problem, wanted bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inUse().TelemetryKey.IsZero() {
		return nil, false
	}
	st := p.statusWith(nil)
	st.Workers = slices.DeleteFunc(slices.Clone(st.Workers), func(w ports.WorkerStatus) bool { return w.Space != own || !w.Ready })
	return st.Health().Problems, true
}

func followProblems(ctx context.Context, s worker.Session, rep *report, log *slog.Logger) {
	for {
		select {
		case <-ctx.Done():
			return
		case b := <-s.Problems:
			var problems []string
			if err := json.Unmarshal(b, &problems); err != nil {
				log.Warn("the supervisor's problems", "err", err)
				continue
			}
			rep.set(func(p *report) { p.machineProblems = problems })
		}
	}
}
