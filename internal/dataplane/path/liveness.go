package path

import (
	"cmp"
	crand "crypto/rand"
	"encoding/binary"
	"io"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path/decide"
)

func (n *Node) linkRand() io.Reader {
	if n.opts.Rand != nil {
		return &lockedReader{mu: &n.randMu, r: n.opts.Rand}
	}
	var seed [32]byte
	_, _ = crand.Read(seed[:]) // it never fails: the program crashes first
	return rand.NewChaCha8(seed)
}

type lockedReader struct {
	mu *sync.Mutex
	r  io.Reader
}

func (r *lockedReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return io.ReadFull(r.r, p)
}

// A failing Options.Rand panics: zeros would draw every range's bottom, a
// fixed rhythm.
func (l *link) drawLocked(b []byte) {
	if _, err := io.ReadFull(l.rand, b); err != nil {
		panic("path: Options.Rand failed: " + err.Error())
	}
}

// initLiveness runs before anyone else can see the link.
func (l *link) initLiveness(now int64, t decide.Timing) {
	var random [12]byte
	l.drawLocked(random[:])
	l.lv = decide.NewLiveness(t, now, random)
}

// answeredLocked reports whether the link came up with this answer.
func (l *link) answeredLocked(now int64, packet bool) bool {
	var random [8]byte
	l.drawLocked(random[:])
	l.lv.Answered(now, packet, random)
	l.lastAnswer.Store(now)
	if l.upSince.Load() == 0 {
		l.upSince.Store(now)
		return true
	}
	return false
}

// Only the writer calls beginWriteLocked, before every transport call that can
// block; endWriteLocked follows once the call returned.
func (l *link) beginWriteLocked() int64 {
	w := l.node.now()
	l.lv.Writing = w
	l.armLocked(w)
	return w
}

func (l *link) endWriteLocked() { l.lv.Writing = 0 }

// armLocked only ever moves the timer earlier: a deadline that moved later
// costs one early fire, which sets the timer anew, not a reset per frame.
func (l *link) armLocked(now int64) {
	next := l.lv.Next()
	if ask := l.nextAskLocked(); ask != 0 && (next == 0 || ask < next) {
		next = ask
	}
	if next == 0 || l.armed != 0 && next >= l.armed || l.closed() {
		return
	}
	l.armed = next
	d := time.Duration(max(next-now, 0))
	if l.timer == nil {
		l.timer = time.AfterFunc(d, l.fire)
		return
	}
	l.timer.Reset(d)
}

func (l *link) fire() {
	now := l.node.now()
	l.lmu.Lock()
	l.armed = 0
	a := l.lv.Check(now)
	ask := l.nextAskLocked() != 0 && l.dueToAskLocked(now)
	l.armLocked(now)
	l.lmu.Unlock()
	if ask {
		l.send(joinFrame(l.node.opts.Ask))
	}
	l.act(a, now)
}

// act runs outside the link's lock.
func (l *link) act(a decide.Actions, now int64) {
	switch {
	case a.Close != "":
		l.close(a.Close, nil)
		return
	case a.Notice:
		l.nb.fails(l, FailureNoAnswer)
		l.sendNotice()
	}
	if a.Probe {
		l.probe(now)
	}
	if a.Siblings {
		for _, s := range l.node.siblings(l) {
			s.nudge(l.node.now(), false)
		}
	}
}

// nudge makes an up link suspect at once. A sibling nudged by a link's second
// probe nudges none of its own.
func (l *link) nudge(now int64, siblings bool) {
	l.lmu.Lock()
	nudged := l.lv.Nudge(now, siblings)
	if nudged {
		l.armLocked(now)
	}
	l.lmu.Unlock()
	if nudged {
		l.probe(now)
	}
}

// Call hint when frames of the link's neighbor, or of a peer it carried,
// arrive another way.
func (l *link) hint(now int64) {
	l.lmu.Lock()
	silent := now-l.lastIn.Load() >= l.lv.R()
	l.lmu.Unlock()
	if silent {
		l.nudge(now, true)
	}
}

// off is where f's seq and ack sit; probeSent is when the probe f answers was
// sent (0: it answers none).
func (l *link) onFrame(now int64, f []byte, off int, probeSent int64) {
	l.lmu.Lock()
	lv := &l.lv
	if probeSent != 0 {
		rtt := lv.Probed(now, probeSent)
		if l.measured != nil { // asked for: how it is now, not smoothed
			rtt = max(now-probeSent, 1)
		}
		l.rtt.Store(rtt)
		l.measuredLocked()
		l.pace.probedLocked(now-probeSent, now)
	}
	seq, ack := binary.BigEndian.Uint32(f[off:]), binary.BigEndian.Uint32(f[off+4:])
	restarted := lv.Read(seq)
	if restarted {
		l.asking.answered, l.asking.askedAt, l.asking.wait = false, 0, 0
	}
	l.pace.ackedLocked(ack, lv.Latest, now, int64(l.node.opts.Response.Max))
	up := lv.Answers(ack, probeSent != 0) && l.answeredLocked(now, f[0] == kindPacket)
	ask := l.dueToAskLocked(now)
	l.armLocked(now)
	l.lmu.Unlock()
	if ask {
		l.send(joinFrame(l.node.opts.Ask))
	}
	if up {
		l.node.opts.Log.Info("link up", l.logAttrs(now)...)
		l.nb.settle()
		close(l.upCh)
		l.node.release(l)
		l.node.linksChanged()
	}
	if on := l.node.opts.OnUp; on != nil && !l.nb.place && (up || restarted && !l.leaving.Load()) {
		on()
	}
}

// The writer closes the link once the notice is out, or decide.CloseGrace closes it
// without.
func (l *link) sendNotice() {
	if !l.sendControl(notice(flagClosing)) {
		l.close(l.closeReason(), nil)
	}
}

func notice(flags byte) *[]byte {
	b := getBuf()
	f := (*b)[:probeSize]
	clear(f)
	f[0], f[1] = kindProbe, flags
	*b = f
	return b
}

// The notice lets the far end close at once instead of waiting for its
// liveness rules.
func (l *link) retire(why string) {
	l.closeWithin(decide.CloseGrace, why)
	l.sendNotice()
}

// closeWithin closes l d from now, if nothing does before.
func (l *link) closeWithin(d time.Duration, why string) {
	now := l.node.now()
	l.lmu.Lock()
	defer l.lmu.Unlock()
	l.lv.CloseWithin(d, now, why)
	l.armLocked(now)
}

func (l *link) livenessAttrs(now int64) []any {
	l.lmu.Lock()
	defer l.lmu.Unlock()
	lv := &l.lv
	ms := func(d int64) time.Duration { return time.Duration(d).Round(time.Millisecond) }
	attrs := []any{"burst_spacing", ms(lv.Spacing)}
	if lv.SuspectSince != 0 {
		attrs = append(attrs, "suspect_for", ms(now-lv.SuspectSince))
	}
	if lv.Writing != 0 {
		attrs = append(attrs, "write_blocked", ms(now-lv.Writing))
	}
	return attrs
}

// endedAs is why l closes when that doesn't come from here: a link that is being
// suspended has its own reason, whoever is first to close it.
func (l *link) endedAs(why string) string {
	if l.leaving.Load() {
		return cmp.Or(l.closeReason(), why)
	}
	return why
}

func (l *link) closeReason() string {
	l.lmu.Lock()
	defer l.lmu.Unlock()
	return l.lv.CloseWhy
}

// siblings are the links a suspect link's second probe also goes to: its
// neighbor's other links, and the next ones of the peers and routes it
// carries.
func (n *Node) siblings(l *link) []*link {
	var out []*link
	add := func(s *link) {
		if s != nil && s != l && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, s := range l.nb.all() {
		add(s)
	}
	next := func(c *hopChoice) {
		c.mu.Lock()
		current := c.current
		c.mu.Unlock()
		if current != l.nb.id {
			return
		}
		for _, h := range *c.hops.Load() {
			if s := n.upLink(h); h != current && s != nil {
				add(s)
				return
			}
		}
	}
	for _, ps := range *n.peers.Load() {
		next(&ps.hopChoice)
	}
	for _, rs := range *n.routes.Load() {
		next(&rs.hopChoice)
	}
	return out
}
