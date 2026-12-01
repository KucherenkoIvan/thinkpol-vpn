package dataplane

import (
	"time"
)

// DefaultMTURaiseHold is how long the links that are up must allow a larger
// overlay MTU before the engine raises it (EngineConfig.MTURaiseHold).
const DefaultMTURaiseHold = 10 * time.Second

// upLinksMTU is the smallest budget of the links that are up; false while
// none of the section's links is.
func (e *Engine) upLinksMTU() (int, bool) {
	mtu, ok := 0, false
	for _, nb := range e.node.Neighbors() {
		for _, l := range nb.Links {
			if !l.Up {
				continue
			}
			if m, known := e.budgets.of(nb.Node, l); known && (!ok || m < mtu) {
				mtu, ok = m, true
			}
		}
	}
	return mtu, ok
}

// overlayMTUOf is the overlay MTU to run a section with: the smallest
// budget of its links that are up, else b.Initial.
func (e *Engine) overlayMTUOf(b LinkBudgets) int {
	prev := e.budgets
	e.budgets = b
	m, ok := e.upLinksMTU()
	e.budgets = prev
	if !ok {
		return b.Initial
	}
	return m
}

// followLinks keeps the overlay MTU at what the links that are up allow
// (docs/design/transports.md "MTU"): it lowers it as soon as a link with a
// smaller budget comes up, since what the overlay sends past that budget
// is lost; it raises it only once a larger one has held for the raise
// hold, so a link that flaps changes it at most once per hold; and with no
// link up it leaves it alone. A change applies the last section again at
// the new MTU, which turns the overlay's IPv6 off below 1280 and back on
// above it. It stops with Close.
func (e *Engine) followLinks() {
	defer close(e.linksFollowed)
	var raise *time.Timer
	var raiseC <-chan time.Time
	var raiseSince time.Time
	for {
		select {
		case <-e.ctx.Done():
			if raise != nil {
				raise.Stop()
			}
			return
		case <-e.linkEvents:
		case <-raiseC:
			raiseC = nil
		}
		e.serial.Lock()
		e.mu.Lock()
		if e.closed || e.section == nil || e.mtu == 0 {
			e.mu.Unlock()
			e.serial.Unlock()
			continue
		}
		target, ok := e.upLinksMTU()
		now := time.Now()
		apply := false
		switch {
		case !ok || target == e.mtu:
			raiseSince = time.Time{}
		case target < e.mtu:
			raiseSince, apply = time.Time{}, true
		case raiseSince.IsZero():
			raiseSince = now
			fallthrough
		default:
			if left := e.cfg.MTURaiseHold - now.Sub(raiseSince); left > 0 {
				if raise == nil {
					raise = time.NewTimer(left)
				} else {
					raise.Reset(left)
				}
				raiseC = raise.C
			} else {
				raiseSince, apply = time.Time{}, true
			}
		}
		if apply {
			from := e.mtu
			err := e.applyTraced(e.ctx, *e.section)
			e.logger().Info("overlay MTU follows the links up", "from", from, "to", e.mtu, "want", target, "ok", err == nil)
		}
		e.mu.Unlock()
		e.serial.Unlock()
	}
}
