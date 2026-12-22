package routetable

import (
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
)

const (
	// warnEvery: a failure that keeps coming back is warned at most once a
	// minute; the ones in between are counted and said with a later warn.
	warnEvery = time.Minute
	// warnTexts caps the distinct failures one site warns a minute: a text
	// that changes on every retry (a count in it) can't warn on every retry.
	warnTexts = 4
)

// warnLimit has no lock: each site's warns come from one goroutine at a time
// (applyGuard's under e.mu, the rest from Enforce while the watcher is paused
// or from the watcher).
type warnLimit struct {
	window time.Time       // when the current window began; zero: none
	said   map[string]bool // the texts warned in it
	// heldBack counts, for at most warnTexts texts, the warns held back since
	// each one's last; others counts the rest, for the next warn of any text
	// to say.
	heldBack map[string]int
	others   int
}

// allow returns, with ok, how many warns were held back since: of that text,
// and of others.
func (l *warnLimit) allow(now time.Time, text string) (ok bool, heldBack, others int) {
	if l.window.IsZero() || now.Sub(l.window) >= warnEvery {
		l.roll(now)
	}
	if l.said[text] || len(l.said) >= warnTexts {
		l.holdBack(text)
		return false, 0, 0
	}
	l.said[text] = true
	heldBack = l.heldBack[text]
	delete(l.heldBack, text)
	others, l.others = l.others, 0
	return true, heldBack, others
}

// roll moves the counts of texts the ending window didn't warn to others: such
// a text may never come back, and its count must still be said.
func (l *warnLimit) roll(now time.Time) {
	for text, n := range l.heldBack {
		if !l.said[text] {
			l.others += n
			delete(l.heldBack, text)
		}
	}
	l.window, l.said = now, map[string]bool{}
}

func (l *warnLimit) holdBack(text string) {
	if l.heldBack == nil {
		l.heldBack = map[string]int{}
	}
	if _, ok := l.heldBack[text]; !ok && len(l.heldBack) >= warnTexts {
		l.others++
		return
	}
	l.heldBack[text]++
}

// reset returns how many warns were held back, of every text, since each one's
// last.
func (l *warnLimit) reset() int {
	n := l.others
	for _, c := range l.heldBack {
		n += c
	}
	*l = warnLimit{}
	return n
}

// warnRetry redacts err's addresses: logs may leave the device.
func (e *Enforcer) warnRetry(l *warnLimit, msg string, err error) {
	text := path.RedactError(err)
	ok, heldBack, others := l.allow(e.now(), text)
	if !ok {
		return
	}
	args := []any{"in", RetryAfter}
	if heldBack > 0 {
		args = append(args, "suppressed", heldBack)
	}
	if others > 0 {
		args = append(args, "suppressed_other", others)
	}
	e.log.Warn(msg, append(args, "err", text)...)
}

// warnTerminal warns a failure nothing retries.
func (e *Enforcer) warnTerminal(l *warnLimit, msg string, err error) {
	args := []any{"err", path.RedactError(err)}
	if n := l.reset(); n > 0 {
		args = append(args, "suppressed", n)
	}
	e.log.Warn(msg, args...)
}

func (e *Enforcer) logCleared(l *warnLimit, msg string) {
	if n := l.reset(); n > 0 {
		e.log.Info(msg, "suppressed", n)
	}
}
