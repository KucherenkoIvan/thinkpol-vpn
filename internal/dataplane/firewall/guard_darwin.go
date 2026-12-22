package firewall

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// guardPoll exists because pf has no event stream. Each poll runs pfctl six
// times, plus at most maxEarlierReads more (none on a stock Mac).
const guardPoll = 10 * time.Second

// IPv6Guard keeps IPv6 from leaving around the tunnel with a pf anchor under
// Apple's com.apple/* hook; /etc/pf.conf is never edited. pf is enabled by
// reference (`pfctl -E`), so the guard neither turns off a pf someone else
// enabled nor leaves pf on after it. The anchor and the reference stay when
// the process dies, so a crash leaves IPv6 confined; the next start removes or
// takes them over.
//
// Apply and Close are called only with the route table's owner lock held;
// Watch only reads.
type IPv6Guard struct {
	mu   sync.Mutex
	poll time.Duration
	pfEnabler
	own func() ([]netip.Addr, error)

	// applied is nil until a good load and after a failed one.
	applied    *appliedGuard
	killStates bool
	// killedUnder: what checkBypass saw when the states were last killed.
	// While valid (every check since saw the same), they aren't killed again.
	killedUnder struct {
		seen  bypasses
		valid bool
	}
	// failing: the last Apply failed, except for unsupported.
	failing bool
	closed  bool
}

// appliedGuard's rules are as pfctl listed them after the load, which isn't
// how they were written.
type appliedGuard struct {
	exempt routetable.Exempt
	table  []netip.Prefix
	rules  []string
}

// exempts leaves out the upstreams' addresses: only DNS to them is exempt, and
// a state names hosts, not ports.
func (a *appliedGuard) exempts(addr netip.Addr) bool {
	for _, p := range a.table {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

var _ routetable.Guard = (*IPv6Guard)(nil)

var errClosed = errors.New("firewall: the IPv6 guard is closed")

func NewIPv6Guard() *IPv6Guard {
	return newIPv6Guard(execPfctl{path: pfctlPath, timeout: pfctlTimeout}, tokenStore{dir: netcfg.StateDir, boot: trusteddir.BootSession}, guardPoll, hostAddrs)
}

func newIPv6Guard(pf pfctl, tokens tokenStore, poll time.Duration, own func() ([]netip.Addr, error)) *IPv6Guard {
	g := &IPv6Guard{poll: poll, own: own, pfEnabler: pfEnabler{pf: pf, tokens: tokens}}
	g.stale = g.statesStale
	return g
}

// Apply leaves what was there when a load fails (a pf transaction). A load pf
// took but load refuses on reading back stays, unverified: flushing it would
// leave an empty anchor, which passes all IPv6. The package doc (macOS:
// loading and checking) has the reasoning.
func (g *IPv6Guard) Apply(ctx context.Context, e routetable.Exempt) (err error) {
	if !validInterface.MatchString(e.TUN) {
		return fmt.Errorf("firewall: TUN %q isn't an interface name", e.TUN)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return errClosed
	}
	if g.failing {
		// Whatever failed (a quick pass above the hook, pf on without the
		// anchor) may have let states be made that the anchor would refuse.
		g.killStates = true
	}
	defer func() { g.failing = err != nil && !errors.Is(err, routetable.ErrGuardUnsupported) }()
	defer func() { err = guardUnsupported(err) }() // runs first
	main, err := g.checkHook(ctx)
	if err != nil {
		// pf may evaluate no hook meanwhile: what got past the anchor is
		// unknown.
		g.statesStale()
		return err
	}
	if a := g.applied; a == nil || !a.exempt.Equal(e) || !g.intact(ctx, a) {
		g.applied = nil
		a, err := g.load(ctx, e)
		if err != nil {
			return err
		}
		g.applied = a
		g.statesStale()
	}
	// After the load, so pf comes on with the guard in place. after (a failed
	// release of an older reference, an unread token with pf on) doesn't stop
	// enforcing, so it is told at the end.
	after, err := g.enable(ctx)
	if err == nil {
		// Last, so the interfaces pf does filter are guarded while something
		// lets IPv6 past the rest.
		b := g.checkBypass(ctx, main, e.TUN)
		err = errors.Join(g.killIfDue(ctx, b), b.asError())
	}
	return errors.Join(err, after)
}

func (g *IPv6Guard) statesStale() {
	g.killStates, g.killedUnder.valid = true, false
}

// sawBypasses gets both an Apply's check and the poll's, so a change the poll
// saw kills at the next Apply even if it is gone by then.
func (g *IPv6Guard) sawBypasses(b bypasses) {
	if b.err != nil || !b.same(g.killedUnder.seen) {
		g.statesStale()
	}
}

// killIfDue doesn't kill again while the same bypasses last: what a bypass
// lets through needs no state, and the anchor lets nothing else make one. A
// check that couldn't read pf can't tell they are the same, so it kills.
func (g *IPv6Guard) killIfDue(ctx context.Context, b bypasses) error {
	g.sawBypasses(b)
	if !g.killStates || g.killedUnder.valid {
		return nil
	}
	if err := g.kill(ctx, g.applied); err != nil {
		return err
	}
	g.killStates = false
	g.killedUnder.seen, g.killedUnder.valid = b, b.err == nil
	return nil
}

// checkHook fails with an ordinary error, retried: the system may not have
// loaded /etc/pf.conf yet (an agent started at boot), or whoever replaced it
// may put the hook back.
func (g *IPv6Guard) checkHook(ctx context.Context) ([]byte, error) { return checkHook(ctx, g.pf) }

// bypass is one way past the guard's anchor; at is set only for a rule: the
// anchor calls that lead to it, and the rule as pfctl lists it.
type bypass struct {
	why, at string
}

// bypasses is in the order pf meets them. read holds every rule read on the
// way; when pf couldn't be read, err stands alone.
type bypasses struct {
	found []bypass
	read  []string
	err   error
}

func (b bypasses) same(o bypasses) bool {
	return slices.Equal(b.found, o.found) && slices.Equal(b.read, o.read)
}

func (b bypasses) asError() error {
	if b.err != nil {
		return b.err
	}
	var why []string
	for _, f := range b.found {
		if !slices.Contains(why, f.why) {
			why = append(why, f.why)
		}
	}
	if len(why) == 0 {
		return nil
	}
	return errors.New("firewall: " + strings.Join(why, "; "))
}

// checkBypass finds every way pf lets outgoing IPv6 past the anchor. An anchor
// under com.apple that sorts before the guard's is a bypass by its existence;
// its rules are walked only for what they add to the findings and to the
// kill's identity (killIfDue).
func (g *IPv6Guard) checkBypass(ctx context.Context, main []byte, tun string) bypasses {
	w := &anchorWalk{pf: g.pf, seen: map[anchorWalkKey]bool{}}
	if err := w.ruleset(ctx, "", "", lines(main), false); err != nil {
		return bypasses{err: err}
	}
	b, err := g.readBypass(ctx)
	if err != nil {
		return bypasses{err: err}
	}
	if s := slices.DeleteFunc(b.skipped, func(n string) bool { return n == "lo0" || n == tun }); len(s) > 0 {
		w.found = append(w.found, bypass{why: fmt.Sprintf("pf skips %s (`set skip on`), so the IPv6 guard never sees its packets", strings.Join(s, ", "))})
	}
	if len(b.before) > 0 {
		w.found = append(w.found, bypass{why: fmt.Sprintf("pf evaluates %s before the IPv6 guard's anchor: a quick pass there lets IPv6 past it", strings.Join(b.before, ", "))})
		if err := w.listed(ctx, appleAnchor+"/*", b.before, false); err != nil {
			return bypasses{err: err}
		}
	}
	return bypasses{found: w.found, read: w.read}
}

// maxEarlierReads bounds the pfctl runs one check spends on what pf evaluates
// before the guard's anchor.
const maxEarlierReads = 16

// anchorWalk reads the rulesets pf evaluates before the guard's anchor, in
// pf's order, for passes that end evaluation. What it can't read, or has no
// runs left for, counts as a bypass.
type anchorWalk struct {
	pf    pfctl
	runs  int
	seen  map[anchorWalkKey]bool
	found []bypass
	read  []string
}

type anchorWalkKey struct {
	anchorCall
	quick bool
}

// ruleset reads ls, the rules of the ruleset at base ("" for the main one,
// read down to the hook), which the anchor calls via led to.
func (w *anchorWalk) ruleset(ctx context.Context, via, base string, ls []string, inQuick bool) error {
	name, where := "pf's main ruleset", "pf's main ruleset"
	if base != "" {
		name, where = "anchor "+base, "anchor "+via
		if inQuick {
			where += " (in a quick anchor)"
		}
	}
	for _, l := range ls {
		f := strings.Fields(l)
		if base == "" && isHook(f) {
			return nil
		}
		at := where + ": " + l
		w.read = append(w.read, at)
		if endsEvaluation(f, inQuick) {
			why := fmt.Sprintf("a pass in %s, which pf evaluates before the IPv6 guard's, lets IPv6 past it", name)
			if base == "" {
				why = fmt.Sprintf("a `pass ... quick` rule above `anchor %s` in pf's main ruleset lets IPv6 past the guard", appleHook)
			}
			w.found = append(w.found, bypass{why: why, at: at})
			continue
		}
		called, rest, ok := anchorRule(l)
		if !ok || !reachesIPv6Out(rest, 0) {
			continue
		}
		c, ok := resolveAnchor(base, called)
		if !ok {
			w.found = append(w.found, bypass{
				why: fmt.Sprintf("%s calls an anchor the IPv6 guard can't name, before its own: a pass there could let IPv6 past it", name),
				at:  at,
			})
			continue
		}
		if err := w.call(ctx, via, c, inQuick || slices.Contains(rest, "quick")); err != nil {
			return err
		}
	}
	return nil
}

func (w *anchorWalk) call(ctx context.Context, via string, c anchorCall, quick bool) error {
	if !c.wildcard {
		return w.anchor(ctx, via, c.path, quick, false)
	}
	if !w.markRead(c, quick) || !w.spend() {
		return nil
	}
	out, err := w.pf.run(ctx, nil, "-a", c.path, "-s", "Anchors")
	children, err := childAnchors(c.path, out, err)
	if err != nil {
		return err
	}
	return w.listed(ctx, chain(via, c.path+"/*"), children, quick)
}

// listed stops at the guard's own anchor: every outgoing IPv6 packet that
// reaches it ends there. pf's names are unique, so a name listed twice is one
// whose newline broke the listing's layout (`a\n` lists as `a` and a blank
// line, right after a real `a`): a bypass, not an error, which would fail
// every retry the same way.
func (w *anchorWalk) listed(ctx context.Context, via string, paths []string, quick bool) error {
	for i, p := range paths {
		if p == GuardAnchor {
			break
		}
		if slices.Contains(paths[:i], p) {
			w.found = append(w.found, bypass{why: fmt.Sprintf("pf lists anchor %s twice, so another anchor's name holds a newline the IPv6 guard can't read: a pass there could let IPv6 past it", p), at: "anchor " + chain(via, p)})
			continue
		}
		if err := w.anchor(ctx, via, p, quick, true); err != nil {
			return err
		}
	}
	return nil
}

// anchor treats a missing anchor as empty when a rule names it (pf calls an
// empty one). One a listing named exists, so if it reads as missing, the guard
// reads it by another name than pf's: a bypass.
func (w *anchorWalk) anchor(ctx context.Context, via, path string, quick, listed bool) error {
	if path == GuardAnchor {
		return nil
	}
	via = chain(via, path)
	if !nameable(path) {
		w.found = append(w.found, bypass{why: fmt.Sprintf("pf evaluates an anchor the IPv6 guard can't read, %q, before its own: a pass there could let IPv6 past it", path), at: "anchor " + via})
		return nil
	}
	if !w.markRead(anchorCall{path: path}, quick) || !w.spend() {
		return nil
	}
	b, exists, err := rulesOf(ctx, w.pf, path, false)
	if err != nil {
		return err
	}
	if !exists && listed {
		w.found = append(w.found, bypass{why: fmt.Sprintf("pf lists anchor %s, but it reads as missing: a pass there could let IPv6 past the IPv6 guard", path), at: "anchor " + via})
		return nil
	}
	ls, err := readLines(b)
	if err != nil {
		return err
	}
	return w.ruleset(ctx, via, path, ls, quick)
}

func chain(via, name string) string {
	if via == "" {
		return name
	}
	return via + " > " + name
}

func (w *anchorWalk) markRead(c anchorCall, quick bool) bool {
	k := anchorWalkKey{c, quick}
	if w.seen[k] {
		return false
	}
	w.seen[k] = true
	return true
}

func (w *anchorWalk) spend() bool {
	w.runs++
	if w.runs == maxEarlierReads+1 {
		w.found = append(w.found, bypass{why: fmt.Sprintf("the IPv6 guard spends at most %d pfctl runs on what pf evaluates before its anchor, and there is more: a pass there could let IPv6 past it", maxEarlierReads)})
	}
	return w.runs <= maxEarlierReads
}

// bypassListing: skipped is every name pf skips, lo0 and the TUN included;
// before, the anchors under com.apple that sort before the guard's.
type bypassListing struct {
	skipped, before []string
}

// readBypass lists none when com.apple is missing: the guard's anchor, under
// it, is missing too, which load and intact see.
func (g *IPv6Guard) readBypass(ctx context.Context) (bypassListing, error) {
	ifcs, err := g.pf.run(ctx, nil, "-s", "Interfaces", "-v")
	if err != nil {
		return bypassListing{}, err
	}
	skips, err := SkippedNames(ifcs.stdout)
	if err != nil {
		return bypassListing{}, err
	}
	anchors, err := g.pf.run(ctx, nil, "-a", appleAnchor, "-s", "Anchors")
	before, err := anchorsBefore(anchors, err)
	if err != nil {
		return bypassListing{}, err
	}
	return bypassListing{skipped: skips, before: before}, nil
}

// load runs with pfctl's rule optimizer off (`-o none`): the default, `basic`,
// re-orders rules (and may merge them into a table), and saneRules expects the
// order and shape the guard wrote.
func (g *IPv6Guard) load(ctx context.Context, e routetable.Exempt) (*appliedGuard, error) {
	table, upstreams := exemptPrefixes(e), upstreamTargets(e)
	if _, err := g.pf.run(ctx, []byte(anchorText(e.TUN, table, upstreams)), "-a", GuardAnchor, "-f", "-", "-o", "none"); err != nil {
		return nil, fmt.Errorf("firewall: load the IPv6 guard: %w", err)
	}
	rules, err := g.listRules(ctx)
	if err != nil {
		return nil, err
	}
	if err := saneRules(rules, e.TUN, upstreams); err != nil {
		return nil, err
	}
	got, err := g.listTable(ctx, exemptTable)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(got, table) {
		return nil, fmt.Errorf("firewall: pf's table %s holds %d entries unlike the %d loaded", exemptTable, len(got), len(table))
	}
	return &appliedGuard{exempt: e, table: table, rules: rules}, nil
}

func (g *IPv6Guard) listRules(ctx context.Context) ([]string, error) {
	b, _, err := rulesOf(ctx, g.pf, GuardAnchor, false)
	if err != nil {
		return nil, err
	}
	return readLines(b)
}

func (g *IPv6Guard) listTable(ctx context.Context, name string) ([]netip.Prefix, error) {
	return listTable(ctx, g.pf, GuardAnchor, name, false, "IPv6 guard")
}

func (g *IPv6Guard) intact(ctx context.Context, a *appliedGuard) bool {
	rules, err := g.listRules(ctx)
	if err != nil || !slices.Equal(rules, a.rules) {
		return false
	}
	table, err := g.listTable(ctx, exemptTable)
	return err == nil && slices.Equal(table, a.table)
}

// kill also kills states to a direct upstream's address: `-k` names hosts, not
// ports, and DNS goes on through its stateless rule. Killing a tunnelled
// connection's state is harmless: the anchor passes it statelessly.
func (g *IPv6Guard) kill(ctx context.Context, a *appliedGuard) error {
	return killStates(ctx, g.pf, g.own, a.exempts, false, "the guard refuses")
}

// flush avoids `-F all`, which would also flush pf's global state table and
// statistics. What pfctl's -F answers for an anchor that doesn't exist is
// unrecorded, so the listing after it decides.
func (g *IPv6Guard) flush(ctx context.Context) error {
	return flushAnchor(ctx, g.pf, GuardAnchor, false, "IPv6 guard", exemptTable)
}

// Close flushes the anchor before releasing the reference, so pf is never left
// off with the anchor still meant to be in place. References still owed go
// before the guard's own, which keeps pf on meanwhile (pf refuses -X while
// off). A failure leaves the guard and its record for the next run's
// routetable.Clear.
func (g *IPv6Guard) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil
	}
	ctx := context.Background()
	g.applied = nil
	err := g.flush(ctx)
	if errors.Is(err, errNoPfctl) {
		return g.forget()
	}
	if err != nil {
		return guardUnsupported(err)
	}
	if err := g.releaseAll(ctx); err != nil {
		return guardUnsupported(err)
	}
	g.closed = true
	return nil
}

func guardUnsupported(err error) error {
	if errors.Is(err, errNoPfctl) && !errors.Is(err, routetable.ErrGuardUnsupported) {
		return fmt.Errorf("%w: %w", routetable.ErrGuardUnsupported, err)
	}
	return err
}

func (g *IPv6Guard) forget() error {
	if err := g.pfEnabler.forget(); err != nil {
		return err
	}
	g.closed = true
	return nil
}

// Watch signals, coalesced, on every poll that finds the guard not whole.
func (g *IPv6Guard) Watch(ctx context.Context) (<-chan struct{}, error) {
	g.mu.Lock()
	closed := g.closed
	g.mu.Unlock()
	if closed {
		return nil, errClosed
	}
	out := make(chan struct{}, 1)
	go func() {
		defer close(out)
		t := time.NewTicker(g.poll)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if g.broken(ctx) {
				select {
				case out <- struct{}{}:
				default:
				}
			}
		}
	}()
	return out, nil
}

// broken reads pf's status first, failing or not: pf passes anything while
// off, and someone else may turn it back on before the next Apply reads it.
func (g *IPv6Guard) broken(ctx context.Context) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || ctx.Err() != nil || (g.applied == nil && !g.failing) {
		return false
	}
	on, onErr := g.enabled(ctx)
	if onErr == nil && !on {
		g.statesStale()
	}
	if g.failing || (onErr == nil && !on) {
		return true
	}
	main, err := g.checkHook(ctx)
	if err != nil {
		g.statesStale() // pf may run no hook meanwhile
		return true
	}
	b := g.checkBypass(ctx, main, g.applied.exempt.TUN)
	g.sawBypasses(b)
	return onErr != nil || b.err != nil || len(b.found) > 0 || !g.intact(ctx, g.applied)
}
