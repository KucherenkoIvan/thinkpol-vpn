package decide

import (
	"slices"
	"time"
)

const (
	// An endpoint that failed waits coolMin, doubled for each failure in a row up to
	// coolMax. Carrying for coolMax ends the row.
	coolMin = 2 * time.Second
	coolMax = 5 * time.Minute
)

const (
	defaultLossRedialMinWait  = 2 * time.Minute
	defaultLossRedialsPerHour = 4
)

// LossRedial limits how often a degraded link is replaced by a fresh one to the
// same endpoint. Zero values are the defaults.
type LossRedial struct {
	Off        bool
	MinWait    time.Duration // between two (default 2 minutes)
	MaxPerHour int           // default 4
}

func (r LossRedial) withDefaults() LossRedial {
	if r.MinWait <= 0 {
		r.MinWait = defaultLossRedialMinWait
	}
	if r.MaxPerHour <= 0 {
		r.MaxPerHour = defaultLossRedialsPerHour
	}
	return r
}

// Rand returns a random number from 0 up to n, without n.
type Rand func(n int64) int64

// Jitter keeps a device's dials from a rhythm an observer could match.
func (r Rand) Jitter(d time.Duration) time.Duration {
	if d < 4 {
		return d
	}
	return d - d/4 + time.Duration(r(int64(d/2)))
}

// Redial is how long to wait between dials of one neighbor.
type Redial struct{ Min, Max time.Duration }

// Endpoints are those of one neighbor, each known by its place in the map's order.
type Endpoints struct {
	redial     Redial
	rand       Rand
	transports []string
	cooldowns  []cooldown // per endpoint
	backoff    time.Duration
	replaced   []int64 // when, the last hour's, each up to a quarter of MinWait late
	// Failures are the dials in a row that failed with nothing carrying.
	Failures int
}

type cooldown struct {
	failures int // in a row
	until    int64
	redialAt int64 // the interval after its last dial
}

func NewEndpoints(transports []string, r Redial, rand Rand) *Endpoints {
	return &Endpoints{redial: r, rand: rand, transports: transports, cooldowns: make([]cooldown, len(transports)), backoff: r.Min}
}

// Dialed: a dial of endpoint i begins, the next one no sooner than interval from now.
func (e *Endpoints) Dialed(i int, now int64, atLeast time.Duration) {
	interval := int64(atLeast)
	e.cooldowns[i].redialAt = now + interval + e.rand(interval/4+1)
}

// OthersFailed: with nothing carrying, every endpoint but one had its turn.
func (e *Endpoints) OthersFailed() bool { return e.Failures >= len(e.transports)-1 }

// DialFailed is the endpoint to dial after i's dial failed with nothing carrying,
// and the wait before it: every endpoint in turn, cooling down or not.
func (e *Endpoints) DialFailed(i int, now int64) (int, time.Duration) {
	next, wait := e.Due((i+1)%len(e.cooldowns), now, e.rand.Jitter(e.backoff))
	e.Failures++
	e.backoff = min(2*e.backoff, e.redial.Max)
	return next, wait
}

// LinkEnded is the endpoint to dial after the link on i, and the wait before it: the
// next in the map's order that isn't cooling down, or else the first to be done, i
// included.
func (e *Endpoints) LinkEnded(i int, now int64) (int, time.Duration) {
	e.backoff, e.Failures = e.redial.Min, 0
	next, count := i, len(e.cooldowns)
	for k := 1; k < count; k++ {
		j := (i + k) % count
		if now >= e.cooldowns[j].until {
			next = j
			break
		}
		if e.cooldowns[j].until < e.cooldowns[next].until {
			next = j
		}
	}
	return e.Due(next, now, e.rand.Jitter(e.backoff))
}

// Moved: the machine is on another network, where earlier failures say nothing.
func (e *Endpoints) Moved() {
	e.backoff, e.Failures = e.redial.Min, 0
	for i := range e.cooldowns {
		e.cooldowns[i].failures, e.cooldowns[i].until = 0, 0
	}
}

// Due is the endpoint to dial next and the wait before it: the first from i on in
// the map's order whose interval is over after wait, or else the first to be.
func (e *Endpoints) Due(i int, now int64, wait time.Duration) (int, time.Duration) {
	first := i
	for k := range e.cooldowns {
		j := (i + k) % len(e.cooldowns)
		if e.cooldowns[j].redialAt <= now+int64(wait) {
			return j, wait
		}
		if e.cooldowns[j].redialAt < e.cooldowns[first].redialAt {
			first = j
		}
	}
	return first, time.Duration(e.cooldowns[first].redialAt - now)
}

// Cool: endpoint i failed. Its link closed, or its dial failed while another link carried.
func (e *Endpoints) Cool(i int, now int64) {
	c := &e.cooldowns[i]
	wait := min(coolMin<<min(c.failures, 10), coolMax)
	c.failures++
	c.until = now + int64(e.rand.Jitter(wait))
}

// Carried: the link on i has been up for d.
func (e *Endpoints) Carried(i int, d time.Duration) {
	if d >= coolMax {
		e.cooldowns[i].failures = 0
	}
}

// Preferred is the endpoint before at to go back to, if one is ready. One of at's
// own transport is left out: both links may share the far end's listener and the
// credential, and a datagram listener keeps one link per credential.
func (e *Endpoints) Preferred(at int, now int64) (int, bool) {
	for i, c := range e.cooldowns[:at] {
		// at too must be ready for a dial: it is the way out if the new link dies.
		if e.transports[i] != e.transports[at] && now >= max(c.until, c.redialAt, e.cooldowns[at].redialAt) {
			return i, true
		}
	}
	return 0, false
}

// Replace reports whether a degraded link is to be replaced now, and counts it.
func (e *Endpoints) Replace(limit LossRedial, now int64) bool {
	limit = limit.withDefaults()
	if limit.Off {
		return false
	}
	e.replaced = slices.DeleteFunc(e.replaced, func(at int64) bool { return now-at >= int64(time.Hour) })
	if k := len(e.replaced); k >= limit.MaxPerHour || k > 0 && now-e.replaced[k-1] < int64(limit.MinWait) {
		return false
	}
	e.replaced = append(e.replaced, now+e.rand(int64(limit.MinWait)/4+1))
	return true
}
