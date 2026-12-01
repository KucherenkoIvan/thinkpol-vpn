package dataplane

import (
	"time"
)

// DefaultMTURaiseHold is how long the links that carry traffic must allow
// a larger overlay MTU before the engine raises it (EngineConfig.MTURaiseHold).
const DefaultMTURaiseHold = 10 * time.Second

// StepMTU names, in logs, a re-apply of the last section at a new overlay
// MTU (followLinks). It is not an Apply: LastApply and
// Status.LastApplyError keep the last Apply's.
const StepMTU Step = "mtu"

// A re-apply at a new MTU that failed is tried again after a backoff in
// this range.
const (
	mtuRetryMin = time.Second
	mtuRetryMax = 30 * time.Second
)

// mapMTU is the overlay MTU an Apply runs its section at, b its links'
// budgets: the smallest budget of the links that carry traffic, never
// above the MTU running now (raising is followLinks', after its hold);
// with no link carrying traffic, the MTU running now, or b.Initial before
// there is one.
func (e *Engine) mapMTU(b LinkBudgets) int {
	m, ok := b.upMTU(e.node.Neighbors())
	switch {
	case e.mtu == 0 && !ok:
		return b.Initial()
	case !ok:
		return e.mtu
	case e.mtu == 0:
		return m
	}
	return min(m, e.mtu)
}

// followLinks keeps the overlay MTU at what the links that carry traffic
// allow (docs/design/transports.md "MTU"): it lowers it as soon as such a
// link has a smaller budget, since what the overlay sends past that budget
// is lost; it raises it only once a larger one has held for the raise
// hold, so a link that flaps changes it at most once per hold; and with no
// link carrying traffic it leaves it alone. A change applies the last
// section again at the new MTU (reapplyLocked), which turns the overlay's
// IPv6 off below 1280 and back on above it; one that fails is tried again
// after a backoff, so the overlay doesn't keep a larger MTU than its links
// carry. After an Apply that failed it only lowers the MTU. It stops with
// Close.
func (e *Engine) followLinks() {
	defer close(e.linksFollowed)
	raise, retry := stoppedTimer(), stoppedTimer()
	defer raise.Stop()
	defer retry.Stop()
	var raiseSince time.Time
	failed, backoff := false, mtuRetryMin
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-e.linkEvents:
		case <-raise.C:
		case <-retry.C:
		}
		e.serial.Lock()
		e.mu.Lock()
		if e.closed || e.section == nil || e.mtu == 0 {
			e.mu.Unlock()
			e.serial.Unlock()
			continue
		}
		target, ok := e.budgets.upMTU(e.node.Neighbors())
		now := time.Now()
		want := e.mtu
		switch {
		case !ok || target == e.mtu:
			raiseSince = time.Time{}
		case target < e.mtu:
			raiseSince, want = time.Time{}, target
		case !e.whole:
			raiseSince = time.Time{}
		default:
			if raiseSince.IsZero() {
				raiseSince = now
			}
			if left := e.cfg.MTURaiseHold - now.Sub(raiseSince); left > 0 {
				raise.Reset(left)
			} else {
				raiseSince, want = time.Time{}, target
			}
		}
		if want != e.mtu || failed && e.whole {
			from := e.mtu
			if step, err := e.reapplyLocked(want); err != nil {
				failed = true
				retry.Reset(backoff)
				e.logger().Warn("overlay MTU re-apply failed", "step", StepMTU, "failed_at", step, "from", from, "to", want,
					"retry_in", backoff, "err", err)
				backoff = min(2*backoff, mtuRetryMax)
			} else {
				failed, backoff = false, mtuRetryMin
				e.logger().Info("overlay MTU follows the links that carry traffic", "from", from, "to", e.mtu)
			}
		}
		e.mu.Unlock()
		e.serial.Unlock()
	}
}

// reapplyLocked applies the last section again at overlay MTU mtu, with
// the engine locked, outside any Apply's trace.
func (e *Engine) reapplyLocked(mtu int) (Step, error) {
	step, err := e.apply(e.ctx, *e.section, mtu)
	e.updateDNS()
	return step, err
}

// stoppedTimer is a timer that hasn't been started.
func stoppedTimer() *time.Timer {
	t := time.NewTimer(time.Hour)
	t.Stop()
	return t
}
