//go:build linux && !android

package supervisor

import (
	"errors"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
)

// takeDirect passes a worker's request on to serveDirect.
func (sn *session) takeDirect(m ipc.Message) error {
	d, err := ipc.DecodeDirect(m)
	if err != nil {
		return err
	}
	select {
	case sn.directs <- d:
		return nil
	default:
		return errors.New("requests for direct ways come faster than they are served")
	}
}

// serveDirect is a goroutine of its own, since SetSpaces holds setMu while it waits
// for workers to stop. What the process holds goes with it.
func (sn *session) serveDirect() {
	g := newGrants(sn.sup.opts.now())
	sn.w.setGrants(nil, g)
	defer func() {
		if sn.w.setGrants(g, nil) {
			if err := sn.sup.followGrants(sn.w); err != nil {
				sn.log.Error("taking back a worker's direct ways", "err", err)
			}
		}
	}()
	for {
		select {
		case <-sn.p.gone:
			return
		case d := <-sn.directs:
			if len(d.To) == 0 {
				if sn.w.dropGrant(g, d.ID) {
					if err := sn.sup.followGrants(sn.w); err != nil {
						sn.log.Error("taking back a direct way", "err", err)
					}
				}
				continue
			}
			answer := ipc.Direct{ID: d.ID}
			if err := sn.grant(g, d); err != nil {
				answer.Why = err.Error()
				sn.log.Debug("a direct way refused", "err", err)
			}
			if m, err := ipc.DirectMessage(answer); err == nil {
				_ = sn.control.TrySend(m) // a full socket: the worker's attempt times out
			}
		}
	}
}

func (sn *session) grant(g *grants, d ipc.Direct) error {
	own, err := AttachedNetworks()
	if err != nil {
		return err
	}
	sn.w.mu.Lock()
	err = g.take(sn.sup.opts.now(), d.ID, d.From, d.To, slices.Concat(own, sn.w.networks))
	sn.w.mu.Unlock()
	if err != nil {
		return err
	}
	if err := sn.sup.followGrants(sn.w); err != nil {
		sn.w.dropGrant(g, d.ID)
		return err
	}
	return nil
}

// setGrants replaces was, unless a later process's are there already; true if was held
// something.
func (w *worker) setGrants(was, g *grants) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g != nil || w.grants == was {
		w.grants = g
	}
	return was != nil && len(was.open) > 0
}

func (w *worker) dropGrant(g *grants, id uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, held := g.open[id]
	delete(g.open, id)
	return held
}

func (w *worker) learned() []Dial {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.grants.dials()
}

// followGrants brings the tables and routes in line with w's grants.
func (s *Supervisor) followGrants(w *worker) error {
	s.setMu.Lock()
	defer s.setMu.Unlock()
	s.mu.Lock()
	if s.closed || s.workers[w.space] != w {
		s.mu.Unlock()
		return nil // its rules went with it
	}
	before := s.spaceEgresses()
	s.mu.Unlock()
	return s.applyTables(before)
}
