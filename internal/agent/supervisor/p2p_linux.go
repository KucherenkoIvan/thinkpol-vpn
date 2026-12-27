//go:build linux && !android

package supervisor

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
)

// takeP2P passes a worker's request on to serveP2P.
func (sn *session) takeP2P(m ipc.Message) error {
	d, err := ipc.DecodeP2P(m)
	if err != nil {
		return err
	}
	select {
	case sn.p2p <- d:
		return nil
	default:
		return errors.New("requests for p2p links come faster than they are served")
	}
}

// serveP2P is a goroutine of its own, since SetSpaces holds setMu while it waits
// for workers to stop. What the process holds goes with it.
func (sn *session) serveP2P() {
	g := learned.NewGrants(sn.sup.opts.now())
	sn.w.setGrants(nil, g)
	defer func() {
		if sn.w.setGrants(g, nil) {
			if err := sn.sup.followGrants(sn.w); err != nil {
				sn.log.Error("taking back a worker's p2p links", "err", err)
			}
		}
	}()
	for {
		select {
		case <-sn.p.gone:
			return
		case d := <-sn.p2p:
			if len(d.To) == 0 {
				if sn.w.dropGrant(g, d.ID) {
					if err := sn.sup.followGrants(sn.w); err != nil {
						sn.log.Error("taking back a p2p link", "err", err)
					}
				}
				continue
			}
			answer := ipc.P2P{ID: d.ID}
			if err := sn.grant(g, d); err != nil {
				answer.Why = err.Error()
				sn.log.Debug("a p2p link refused", "err", err)
			}
			if m, err := ipc.P2PMessage(answer); err == nil {
				_ = sn.control.TrySend(m) // a full socket: the worker's attempt times out
			}
		}
	}
}

func (sn *session) grant(g *learned.Grants, d ipc.P2P) error {
	own, err := learned.Attached()
	if err != nil {
		return err
	}
	sn.w.mu.Lock()
	if slices.ContainsFunc(d.To, sn.w.dialsByExit) {
		err = errors.New("the map has a link dial it by the egress interface")
	} else {
		err = g.Take(sn.sup.opts.now(), d.ID, d.From, d.To, slices.Concat(own, sn.w.networks))
	}
	sn.w.mu.Unlock()
	if err != nil {
		return err
	}
	// The members are refused first: the root's tables can't tell them from the worker.
	if err = sn.wired.followEgress(sn.sup.currentSpaceEgress(sn.w)); err == nil {
		err = sn.sup.followGrants(sn.w)
	}
	if err == nil && sn.wired != nil {
		err = flushEarly(d)
	}
	if err != nil {
		sn.w.dropGrant(g, d.ID)
		sn.w.signal(sn.w.egressChanged)
	}
	return err
}

// flushEarly deletes the conntrack entries of what came from d's addresses before the
// worker sent anything, as after a restart. The root took it for its own, and would
// have the worker's packets leave from another port, which the far end doesn't know.
func flushEarly(d ipc.P2P) error {
	for _, to := range d.To {
		f := &netlink.ConntrackFilter{}
		if err := errors.Join(
			f.AddProtocol(unix.IPPROTO_UDP),
			f.AddIP(netlink.ConntrackOrigSrcIP, to.Addr().Unmap().AsSlice()),
			f.AddPort(netlink.ConntrackOrigSrcPort, to.Port()),
			f.AddPort(netlink.ConntrackOrigDstPort, d.From),
		); err != nil {
			return err
		}
		if _, err := netlink.ConntrackDeleteFilters(netlink.ConntrackTable, unix.AF_INET, f); err != nil {
			return fmt.Errorf("conntrack: flush what came from %v: %w", to, err)
		}
	}
	return nil
}

// setGrants replaces was, unless a later process's are there already; true if was held
// something.
func (w *worker) setGrants(was, g *learned.Grants) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g != nil || w.grants == was {
		w.grants = g
	}
	return len(was.Ways()) > 0
}

func (w *worker) dropGrant(g *learned.Grants, id uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return g.Drop(id)
}

// learned leaves out what a later map has a link dial by the egress interface.
func (w *worker) learned() (out []Dial) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, l := range w.grants.Ways() {
		if !w.dialsByExit(l.To) {
			out = append(out, Dial{Address: l.To, Network: "udp", From: l.From})
		}
	}
	return out
}

// dialsByExit: a p2p link there would show the other end this machine's own address.
// The caller holds w.mu.
func (w *worker) dialsByExit(to netip.AddrPort) bool {
	return slices.Contains(w.dials, Dial{Address: netip.AddrPortFrom(to.Addr().Unmap(), to.Port()), Network: "udp", ByEgressInterface: true})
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
	egresses := s.spaceEgresses()
	s.mu.Unlock()
	defer w.signal(w.egressChanged)
	return s.applyTables(egresses)
}
