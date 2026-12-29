package dataplane

import (
	"time"
)

// DefaultMTURaiseHold is how long the links that carry traffic must allow
// a larger overlay MTU before the engine raises it (EngineConfig.MTURaiseHold).
const DefaultMTURaiseHold = 10 * time.Second

// StepMTU appears in logs only: a re-apply by followLinks is not an Apply, and
// LastApply and Status.LastApplyError keep the last Apply's.
const StepMTU Step = "mtu"

// A failed MTU re-apply is retried with this backoff: until one works, the
// overlay may run above its links' budget and lose packets.
const (
	mtuRetryMin = time.Second
	mtuRetryMax = 30 * time.Second
)

// mapMTU never goes above the MTU running now: raising is followLinks', after
// its hold.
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

// followLinks keeps the overlay MTU at what the links that carry traffic allow
// (docs/design/transports.md "MTU"). It lowers it at once, since what the
// overlay sends past a link's budget is lost, and raises it only once a larger
// one has held for MTURaiseHold, so a flapping link changes it at most once
// per hold. After an Apply that failed it only lowers it.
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
		if e.whole && e.budgets.outdated() {
			// Failed, it leaves the budgets as new as they get: retried below.
			_, err := e.reapplyLocked(e.mtu)
			failed = failed || err != nil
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

// The engine must be locked. It is outside any Apply's trace.
func (e *Engine) reapplyLocked(mtu int) (Step, error) {
	step, err := e.apply(e.ctx, *e.section, mtu)
	e.updateDNS()
	e.updateOutlet()
	return step, err
}

func stoppedTimer() *time.Timer {
	t := time.NewTimer(time.Hour)
	t.Stop()
	return t
}
