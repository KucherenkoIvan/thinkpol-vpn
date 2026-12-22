package firewall

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
)

// errNoPfctl: each owner wraps it into its own unsupported error.
var errNoPfctl = errors.New("firewall: no pfctl")

// pfEnabler holds pf enabled by a reference of its owner's own (`pfctl -E`),
// recorded as soon as it is taken. The package doc (macOS: enabling pf by
// reference) has the reasoning.
type pfEnabler struct {
	pf     pfctl
	tokens tokenStore
	// stale is told whenever pf's states need checking anew.
	stale func()
	// hookInserts is the count this owner last enforced after.
	hookInserts uint64
	// token is the reference held; a zero value in it is one known by its pid
	// only. recorded says the record has it as it is.
	token    *pfToken
	recorded bool
	// owed are references takeReference replaced that pf may still list. They
	// are released only once the record names the new one, and kept while a
	// release fails.
	owed []pfToken
}

func hostAddrs() ([]netip.Addr, error) {
	ifas, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, ifa := range ifas {
		if n, ok := ifa.(*net.IPNet); ok {
			if a, ok := netip.AddrFromSlice(n.IP); ok {
				out = append(out, a.Unmap())
			}
		}
	}
	return out, nil
}

var errNoHook = fmt.Errorf("firewall: pf's main ruleset has no `anchor %s`: the system hasn't loaded /etc/pf.conf yet, or it was flushed or replaced", appleHook)

func checkHook(ctx context.Context, pf pfctl) ([]byte, error) {
	out, err := pf.run(ctx, nil, "-s", "rules")
	if err != nil {
		return nil, err
	}
	if _, err := readLines(out.stdout); err != nil {
		return nil, err
	}
	if hooked(out.stdout) == hookMissing {
		return out.stdout, errNoHook
	}
	return out.stdout, nil
}

var errHookRestored = fmt.Errorf("%w; it was put back, but until then nothing was refused", errNoHook)

// hookInserts counts the hooks put back, by the guard or the kill switch: each
// has states to kill and a gap to report after the other's too.
var hookInserts atomic.Uint64

// ensureHook puts the hook back into a main ruleset without it. restored says
// this owner enforced nothing for a while, whoever put the hook back: the caller
// goes on enforcing and then fails with it. Whoever keeps flushing pf thus keeps
// the failure in the status, and gets the hook back once per Apply.
func (pe *pfEnabler) ensureHook(ctx context.Context) (main []byte, restored, err error) {
	main, err = checkHook(ctx, pe.pf)
	if err == nil {
		if n := hookInserts.Load(); n != pe.hookInserts {
			pe.hookInserts, restored = n, errHookRestored
			pe.stale()
		}
		return main, restored, nil
	}
	pe.stale() // pf may have evaluated no hook
	if !errors.Is(err, errNoHook) {
		return nil, nil, err
	}
	for _, l := range lines(main) {
		// A narrowed hook, or one pfctl lists in a form isHook can't read:
		// the latter would get another line at every Apply.
		if strings.HasPrefix(l, "anchor ") && strings.Contains(l, appleAnchor+"/*") {
			return nil, nil, fmt.Errorf("%w, but one thinkpol can't use: %q", err, l)
		}
	}
	if ierr := pe.pf.insertHook(); ierr != nil {
		return nil, nil, fmt.Errorf("%w; putting it back failed: %w", err, ierr)
	}
	pe.hookInserts = hookInserts.Add(1)
	main, err = checkHook(ctx, pe.pf)
	return main, errHookRestored, err
}

func rulesOf(ctx context.Context, pf pfctl, anchor string, verbose bool) (rules []byte, exists bool, err error) {
	args := []string{"-a", anchor, "-s", "rules"}
	if verbose {
		args = append(args, "-v")
	}
	out, err := pf.run(ctx, nil, args...)
	if err != nil {
		if AnchorMissing(out.stderr) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return out.stdout, true, nil
}

var errNoTable = errors.New("firewall: pf's table doesn't exist")

func listTable(ctx context.Context, pf pfctl, anchor, name string, both bool, owner string) ([]netip.Prefix, error) {
	out, err := pf.run(ctx, nil, "-a", anchor, "-t", name, "-T", "show")
	if err != nil {
		if noTable(out.stderr) {
			return nil, fmt.Errorf("%w (the %s's %s): %w", errNoTable, owner, name, err)
		}
		return nil, err
	}
	table, err := parseTableOf(out.stdout, both)
	if err != nil {
		return nil, fmt.Errorf("the %s's %s: %w", owner, name, err)
	}
	return table, nil
}

func (pe *pfEnabler) enabled(ctx context.Context) (bool, error) {
	out, err := pe.pf.run(ctx, nil, "-s", "info")
	if err != nil {
		return false, err
	}
	return ParsePfEnabled(out.stdout)
}

func (pe *pfEnabler) references(ctx context.Context) ([]pfReference, bool, error) {
	out, err := pe.pf.run(ctx, nil, "-s", "References")
	if err != nil {
		return nil, false, fmt.Errorf("firewall: pf's references: %w", err)
	}
	refs, understood := parseReferences(out)
	return refs, understood, nil
}

// errUnreadToken: a reference whose token neither pfctl -E's output nor pf's
// listing gives. It is recorded by pid, and Apply and Close fail until the
// token is known or the reference is gone.
var errUnreadToken = errors.New("firewall: pf's enable token is unknown")

// resolve finds the token of a reference known by its pid only. ok false with
// a nil error: pf lists no reference of that pid any more.
func (pe *pfEnabler) resolve(ctx context.Context, t pfToken) (uint64, bool, error) {
	refs, understood, err := pe.references(ctx)
	if err != nil {
		return 0, false, err
	}
	if !understood {
		return 0, false, fmt.Errorf("%w (pfctl pid %d): %w", errUnreadToken, t.pid, errUnreadReferences)
	}
	if v, ok := byPid(refs, t.pid); ok {
		return v, true, nil
	}
	if slices.ContainsFunc(refs, func(r pfReference) bool { return r.pid == t.pid }) {
		return 0, false, fmt.Errorf("%w (pfctl pid %d)", errUnreadToken, t.pid)
	}
	return 0, false, nil
}

// errUnreadReferences: in a listing thinkpol can't read, a reference's absence
// proves nothing.
var errUnreadReferences = errors.New("firewall: pf's references listed in a form thinkpol can't read")

// enable makes sure pf is on with a reference of its owner's, and the record
// names it. after is a failure that leaves pf on and the reference recorded:
// the caller goes on enforcing and tells it afterwards. With pf off, an unread
// token is err: the bypass check and the kill would vouch for states pf goes
// on passing.
func (pe *pfEnabler) enable(ctx context.Context) (after, err error) {
	on, err := pe.enabled(ctx)
	if err != nil {
		return nil, err
	}
	if !on {
		// What pf passed while off needs checking once it is on again,
		// whatever stops this Apply first.
		pe.stale()
	}
	if err := pe.adoptRecord(); err != nil {
		return nil, err
	}
	if rerr := pe.resolveToken(ctx); rerr != nil {
		if on && errors.Is(rerr, errUnreadToken) {
			if err := pe.recordToken(); err != nil {
				return nil, err
			}
			return errors.Join(rerr, pe.releaseOwed(ctx)), nil
		}
		return nil, rerr
	}
	if on && pe.token != nil {
		if err := pe.recordToken(); err != nil {
			return nil, err
		}
		return pe.releaseOwed(ctx), nil
	}
	// Off (marked above), or on without a reference of the owner's (someone
	// else's, or a plain `pfctl -e`): states pf holds from then need checking.
	pe.stale()
	return pe.takeReference(ctx)
}

func (pe *pfEnabler) adoptRecord() error {
	if pe.token != nil {
		return nil
	}
	t, state, err := pe.tokens.read()
	switch {
	case err != nil:
		return err
	case state == recordHeld && slices.Contains(pe.owed, t):
		// A failed write left the record naming a reference this owner
		// replaced: owed, not held. The next write replaces the record.
		return nil
	case state == recordHeld:
		pe.token, pe.recorded = &t, true
	case state == recordStale:
		return pe.tokens.remove()
	}
	return nil
}

func (pe *pfEnabler) resolveToken(ctx context.Context) error {
	if pe.token == nil || pe.token.value != 0 {
		return nil
	}
	t, err := pe.resolvedToken(ctx, pe.token)
	if err != nil {
		return err
	}
	pe.token, pe.recorded = t, false
	return nil
}

// resolvedToken is nil when pf no longer lists that pid's reference.
func (pe *pfEnabler) resolvedToken(ctx context.Context, t *pfToken) (*pfToken, error) {
	if t == nil || t.value != 0 {
		return t, nil
	}
	v, ok, err := pe.resolve(ctx, *t)
	if err != nil || !ok {
		return nil, err
	}
	return &pfToken{value: v, pid: t.pid}, nil
}

func (pe *pfEnabler) recordToken() error {
	if pe.recorded {
		return nil
	}
	if err := pe.tokens.write(*pe.token); err != nil {
		return err
	}
	pe.recorded = true
	return nil
}

// takeReference: after is what went wrong once pf is on by the new, recorded
// reference; err means pf isn't enabled, or the reference isn't recorded.
func (pe *pfEnabler) takeReference(ctx context.Context) (after, err error) {
	old := pe.token
	out, err := pe.pf.run(ctx, nil, "-E")
	if err != nil {
		return nil, fmt.Errorf("firewall: enable pf: %w", err)
	}
	if old != nil {
		pe.owed = append(pe.owed, *old)
	}
	t := pfToken{pid: out.pid}
	v, perr := parseToken(out)
	var rerr error
	if perr == nil {
		t.value = v
	} else if v, ok, err := pe.resolve(ctx, t); ok {
		t.value = v
	} else {
		rerr = err
	}
	pe.token, pe.recorded = &t, false
	if err := pe.recordToken(); err != nil {
		return nil, err
	}
	after = pe.releaseOwed(ctx)
	if t.value == 0 {
		after = errors.Join(after, unreadToken(t.pid, perr, rerr))
	}
	return after, nil
}

// releaseOwed runs only once pf is on: pf refuses -X while off. What fails
// stays owed for the next Apply or Close.
func (pe *pfEnabler) releaseOwed(ctx context.Context) error {
	var errs []error
	var kept []pfToken
	for _, old := range pe.owed {
		if err := pe.release(ctx, old); err != nil {
			kept = append(kept, old)
			errs = append(errs, fmt.Errorf("firewall: pf enabled anew, but releasing the reference it held before failed (pid %d): %w", old.pid, err))
		}
	}
	pe.owed = kept
	return errors.Join(errs...)
}

func unreadToken(pid int, perr, rerr error) error {
	switch {
	case errors.Is(rerr, errUnreadToken):
		return fmt.Errorf("%w; %w", rerr, perr)
	case rerr != nil:
		return fmt.Errorf("%w (pfctl pid %d): %w; %w", errUnreadToken, pid, perr, rerr)
	}
	return fmt.Errorf("%w (pfctl pid %d): %w", errUnreadToken, pid, perr)
}

// release does nothing for a token listed as someone else's: the value was
// reused.
func (pe *pfEnabler) release(ctx context.Context, t pfToken) error {
	refs, understood, err := pe.references(ctx)
	if err != nil {
		return err
	}
	if !understood {
		// Fail, so Close keeps the record and a later one retries.
		return errUnreadReferences
	}
	if referenced(refs, t) != refOurs {
		return nil
	}
	if _, err := pe.pf.run(ctx, nil, "-X", fmt.Sprint(t.value)); err != nil {
		return fmt.Errorf("firewall: release pf's reference: %w", err)
	}
	return nil
}

// killStates covers IPv6 only, or with both either family. what says whose
// refusal it is, for the error.
func killStates(ctx context.Context, pf pfctl, ownAddrs func() ([]netip.Addr, error), allowed func(netip.Addr) bool, both bool, what string) error {
	out, err := pf.run(ctx, nil, "-s", "states")
	if err != nil {
		return fmt.Errorf("firewall: pf's states: %w", err)
	}
	states, err := parseStatesOf(out.stdout, both)
	if err != nil {
		return fmt.Errorf("firewall: pf's states: %w", err)
	}
	if len(states) == 0 {
		return nil
	}
	own, err := ownAddrs()
	if err != nil {
		return fmt.Errorf("firewall: the host's addresses: %w", err)
	}
	type pair struct{ local, remote netip.Addr }
	var pairs []pair
	for _, addrs := range states {
		var local, remote []netip.Addr
		for _, x := range addrs {
			if slices.Contains(own, x) {
				local = append(local, x)
			} else {
				remote = append(remote, x)
			}
		}
		for _, l := range local {
			for _, r := range remote {
				if !r.IsLoopback() && !allowed(r) {
					pairs = append(pairs, pair{l, r})
				}
			}
		}
	}
	slices.SortFunc(pairs, func(x, y pair) int {
		if c := x.local.Compare(y.local); c != 0 {
			return c
		}
		return x.remote.Compare(y.remote)
	})
	for _, p := range slices.Compact(pairs) {
		for _, args := range [][]string{{"-k", p.local.String(), "-k", p.remote.String()}, {"-k", p.remote.String(), "-k", p.local.String()}} {
			if _, err := pf.run(ctx, nil, args...); err != nil {
				return fmt.Errorf("firewall: kill pf's states %s: %w", what, err)
			}
		}
	}
	return nil
}

// flushAnchor avoids `-F all`, which would also flush pf's global state table
// and statistics. What pfctl's -F answers for an anchor that doesn't exist is
// unrecorded, so the listing after it decides.
func flushAnchor(ctx context.Context, pf pfctl, anchor string, both bool, owner string, tables ...string) error {
	noRules := func(ctx context.Context) error {
		b, _, err := rulesOf(ctx, pf, anchor, false)
		if err != nil {
			return err
		}
		rules, err := readLines(b)
		if err == nil && len(rules) > 0 {
			err = fmt.Errorf("firewall: pf still lists %d rules in the %s's anchor", len(rules), owner)
		}
		return err
	}
	tableGone := func(ctx context.Context) error {
		for _, table := range tables {
			_, err := listTable(ctx, pf, anchor, table, both, owner)
			switch {
			case errors.Is(err, errNoTable):
				continue
			case err == nil:
				return fmt.Errorf("firewall: pf still holds the %s's table %s", owner, table)
			}
			return err
		}
		return nil
	}
	for _, step := range []struct {
		modifier string
		empty    func(context.Context) error
	}{{"rules", noRules}, {"Tables", tableGone}} {
		_, err := pf.run(ctx, nil, "-a", anchor, "-F", step.modifier)
		if errors.Is(err, errNoPfctl) {
			return err
		}
		if lerr := step.empty(ctx); lerr != nil {
			return fmt.Errorf("firewall: remove the %s: %w", owner, errors.Join(err, lerr))
		}
	}
	return nil
}

// releaseAll releases the owed first: pf stays on by the held reference
// meanwhile (pf refuses -X while off). A failure keeps the record for a later
// try.
func (pe *pfEnabler) releaseAll(ctx context.Context) error {
	t := pe.token
	if t == nil {
		rec, state, err := pe.tokens.read()
		if err != nil {
			return err
		}
		if state == recordHeld {
			t = &rec
		}
	}
	t, err := pe.resolvedToken(ctx, t)
	if err != nil {
		return err
	}
	for len(pe.owed) > 0 {
		if err := pe.release(ctx, pe.owed[0]); err != nil {
			return err
		}
		pe.owed = pe.owed[1:]
	}
	if t != nil {
		if err := pe.release(ctx, *t); err != nil {
			return err
		}
	}
	return pe.forget()
}

func (pe *pfEnabler) forget() error {
	if err := pe.tokens.remove(); err != nil {
		return err
	}
	pe.token, pe.recorded, pe.owed = nil, false, nil
	return nil
}
