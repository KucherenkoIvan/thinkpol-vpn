package dataplane

import "time"

// Steps only the Apply trace names: neither fails an Apply.
const (
	// An unavailable preset fails closed and is in Status.
	StepRules Step = "rules"
	// StepRouteTableShrink removes, first, the direct routes the new rules don't
	// keep; a failure falls back to nothing direct.
	StepRouteTableShrink Step = "route_table_shrink"
)

// ApplyTrace is the last Apply, for diagnostics. A step's time runs from the
// end of the one before it.
type ApplyTrace struct {
	Started time.Time
	Took    time.Duration
	Failed  Step
	Steps   []ApplyStep
}

type ApplyStep struct {
	Step   Step
	Took   time.Duration
	Failed bool
}

// Only the goroutine running the Apply touches it.
type applyTrace struct {
	ApplyTrace
	last time.Time
}

func newApplyTrace(now time.Time) *applyTrace {
	return &applyTrace{ApplyTrace: ApplyTrace{Started: now}, last: now}
}

// A nil trace means no Apply is in progress.
func (t *applyTrace) mark(step Step, err error) {
	if t == nil {
		return
	}
	now := time.Now()
	t.Steps = append(t.Steps, ApplyStep{Step: step, Took: now.Sub(t.last), Failed: err != nil})
	t.last = now
}

func (t *applyTrace) done(failed Step) ApplyTrace {
	tr := t.ApplyTrace
	tr.Took, tr.Failed = time.Since(t.Started), failed
	return tr
}
