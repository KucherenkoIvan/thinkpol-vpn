package safety

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// pfSkipAction loads pf's main ruleset as `set skip on <Iface>` followed
// by the stock rules (/etc/pf.conf, Apple's hook included). The kernel
// takes a name ending in a letter as a prefix of interfaces named it plus
// a number, so `set skip on lo` skips lo0. Its undo loads pf.conf's text
// again, the very bytes the precondition checked and the load used
// (Conf), so the change is refused unless the rules loaded now are the
// baseline's, nothing is skipped (loading pf.conf would drop a skip
// someone else loaded), and every rule the baseline had is one that text
// loads into the main ruleset (`pfctl -n`, its anchors named from the
// text: stockRules, which refuses a pf.conf it can't line up for sure).
// That checks the baseline's rules are among pf.conf's, not that they are
// all of them: a pf.conf edited and not loaded yet leaves
// rules the baseline didn't have after the undo, LEFT, never a false
// CLEAN. pf's limits, timeouts and debug level aren't checked: loading
// pf.conf resets them, so values another app set come out LEFT, never
// CLEAN. On a Mac whose pfctl marks no skipped interface, the skip checks
// (the precondition's and the undo's) see nothing, so a ruleset of
// another app's that is the stock rules plus a skip of its own can be
// loaded over, and every run there ends LEFT, never CLEAN (doc.go). It
// never flushes, disables or edits anything.
type pfSkipAction struct {
	Iface string `json:"iface"`
	// Conf: /etc/pf.conf's text as pre read and checked it. apply loads
	// exactly it after the skip and journals it with what the load left,
	// so the undo reloads the same bytes, whatever the file holds by then.
	Conf []byte `json:"conf,omitempty"`
	// Loaded, Rules, Nat and Skips: what the run's load left in pf's main
	// rules, nat rules and skipped interfaces, journaled once it has run
	// (learnt). The undo reloads only while all three are still what pf
	// holds.
	Loaded bool     `json:"loaded,omitempty"`
	Rules  []string `json:"rules,omitempty"`
	Nat    []string `json:"nat,omitempty"`
	Skips  []string `json:"skips,omitempty"`
	// Failed: why apply stopped before it could journal what the load
	// left (the load failed, or pf couldn't be read after it), journaled
	// instead, so the undo's LEFT names the cause.
	Failed string `json:"failed,omitempty"`
}

func decodePfSkip(params json.RawMessage) (action, error) {
	return decodeStrict[pfSkipAction](params)
}

func (a *pfSkipAction) validate() error {
	if !ifaceName.MatchString(a.Iface) {
		return fmt.Errorf("pf-skip: bad interface name %q", a.Iface)
	}
	return nil
}

func (a *pfSkipAction) line() string     { return "set skip on " + a.Iface }
func (*pfSkipAction) kind() string       { return kindPfSkip }
func (*pfSkipAction) lifetime() lifetime { return volatile }
func (a *pfSkipAction) does() string {
	return fmt.Sprintf("load pf's main ruleset: %q, then %s", a.line(), pfConfPath)
}
func (a *pfSkipAction) undoText() string {
	return fmt.Sprintf("while pf holds the rules, nat and skips this load set, unless the skip pf listed after it is gone: pfctl -f - fed %s, "+
		"once more if only this run's skip still differs from the baseline, with no other skip listed; a skip pf never listed: that load once, then LEFT; never a flush",
		checkedConf)
}

// pfConfControls are the surfaces loading /etc/pf.conf sets: the undo
// reloads until they match the baseline.
var pfConfControls = []string{"pf-rules", "pf-nat", "pf-skip"}

// pre refuses unless the loaded rules are the baseline's, nothing is
// skipped, and the baseline's rules, of which there is at least one, are
// among what /etc/pf.conf loads into the main ruleset, each as often as
// it loads it (stockRules: `pfctl -n` parses pf.conf's text, read once,
// and loads nothing): otherwise the undo would replace someone's rules or
// skips. An empty listing would make that last check prove nothing. The
// text it checked is the action's Conf, all apply and the undo load. A
// spec naming what a load set, or a text of its own, is refused: only pre
// and apply learn those. The skips check sees nothing on a Mac whose
// pfctl marks no skipped interface (the type's doc).
func (a *pfSkipAction) pre(ctx context.Context, h *host) error {
	if a.Conf != nil || a.Loaded || a.Rules != nil || a.Nat != nil || a.Skips != nil || a.Failed != "" {
		return errors.New("pf-skip names no pf.conf text or loaded rules before it runs")
	}
	if h.baseline == nil {
		return errors.New("no baseline")
	}
	for _, name := range pfConfControls {
		now, err := h.readSurface(ctx, name)
		if err != nil {
			return err
		}
		if !slices.Equal(now, h.baseline.Lines[name]) {
			return fmt.Errorf("%s differs from the baseline", name)
		}
	}
	if skips := h.baseline.Lines["pf-skip"]; len(skips) > 0 {
		return fmt.Errorf("pf skips %v already: loading %s back would drop it", skips, pfConfPath)
	}
	if len(h.baseline.Lines["pf-rules"]) == 0 {
		return errors.New("pf's main rules listed nothing at the baseline: whether they are among what pf.conf loads can't be checked")
	}
	conf, err := readPfConf()
	if err != nil {
		return err
	}
	argv := []string{pfctlPath, "-n", "-v", "-f", "-"}
	out := h.run(ctx, argv, conf)
	name := fmt.Sprintf("actions/pf-skip-%d.stock-parse", time.Now().UnixNano())
	h.saveOutput(name, argv, out)
	if h.evidence != nil {
		if err := h.evidence.writeFile(name+".conf", conf); err != nil {
			h.log("evidence: %v", err)
		}
	}
	if err := checked(out); err != nil {
		return fmt.Errorf("pfctl -n -v -f - fed %s's text: %w", pfConfPath, err)
	}
	stock, err := stockRules(conf, listingLines(out.Stdout))
	if err != nil {
		return err
	}
	for _, l := range append(slices.Clone(h.baseline.Lines["pf-rules"]), h.baseline.Lines["pf-nat"]...) {
		i := slices.Index(stock, l)
		if i < 0 {
			return fmt.Errorf("the loaded rule %q isn't one %s loads (or not as often)", l, pfConfPath)
		}
		stock = slices.Delete(stock, i, i+1)
	}
	a.Conf = conf
	return nil
}

// readPfConf reads /etc/pf.conf's text, a regular file only root may
// write. The core's tests read their own, so none reads the host's.
var readPfConf = func() ([]byte, error) {
	if err := rootFile(pfConfPath); err != nil {
		return nil, err
	}
	return os.ReadFile(pfConfPath)
}

// checkedConf names what apply and the undo load: Conf, pf.conf's text as
// the pre-check read and checked it, never the file as it is by then.
const checkedConf = pfConfPath + " as checked"

// confKinds are the wildcard anchor calls a pf.conf may hold, in the
// order `pfctl -n -v` prints the main ruleset's (recorded on a Mac:
// scrub, nat, rdr, filter, dummynet). binat-anchor isn't one: no
// recording shows where pfctl prints it.
var confKinds = []string{"scrub-anchor", "nat-anchor", "rdr-anchor", "anchor", "dummynet-anchor"}

// confWildcard is a line of pf.conf calling a wildcard anchor by name
// and nothing else; confLoad one loading an anchor's rules from a file;
// parsedWildcard a wildcard anchor as `pfctl -n -v` prints it, the name
// left out ("/*").
var (
	confWildcard   = regexp.MustCompile(`^(scrub-anchor|nat-anchor|rdr-anchor|dummynet-anchor|anchor)[ \t]+"(` + anchorName + `)/\*"$`)
	confLoad       = regexp.MustCompile(`^load[ \t]+anchor[ \t]+"` + anchorName + `"[ \t]+from[ \t]+"[^"\s]+"$`)
	parsedWildcard = regexp.MustCompile(`^(scrub-anchor|nat-anchor|rdr-anchor|dummynet-anchor|anchor) "/\*"(.*)$`)
)

const anchorName = `[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*`

// confAnchor is a wildcard anchor call of pf.conf's.
type confAnchor struct{ kind, name string }

// stockRules are the main-ruleset rules pf.conf (conf, its text) loads,
// from what `pfctl -n -v` printed parsing it (parsed). pfctl prints a
// wildcard anchor without the name the kernel lists, so the names come
// back from the text, and only a pf.conf whose main ruleset the text
// tells for sure is taken (confAnchors): wildcard anchor calls with no
// options, `load anchor` lines, comments. pfctl prints its main ruleset
// first, kind by kind (confKinds), each in the text's order, then the
// rules of the files `load anchor` reads: so the first printed lines,
// one per call, must be those calls' nameless lines, kind for kind, or
// it refuses; each gets its call's name. Every line printed after them
// is a loaded file's, never a main-ruleset rule, so a live main rule
// matching one (another app's anchor, or a pass rule like one of the
// file's) matches nothing pf.conf loads.
func stockRules(conf []byte, parsed []string) ([]string, error) {
	calls, err := confAnchors(conf)
	if err != nil {
		return nil, err
	}
	var want []confAnchor
	for _, kind := range confKinds {
		for _, c := range calls {
			if c.kind == kind {
				want = append(want, c)
			}
		}
	}
	if len(parsed) < len(want) {
		return nil, fmt.Errorf("pfctl -n printed %d rules for pf.conf's %d anchor calls: its main ruleset can't be lined up with pf.conf's text", len(parsed), len(want))
	}
	rules := make([]string, 0, len(want))
	for i, c := range want {
		m := parsedWildcard.FindStringSubmatch(parsed[i])
		if m == nil || m[1] != c.kind {
			return nil, fmt.Errorf("pfctl -n printed %q where pf.conf's %s %q comes in its main ruleset: the main ruleset can't be lined up with pf.conf's text",
				parsed[i], c.kind, c.name+"/*")
		}
		rules = append(rules, c.kind+` "`+c.name+`/*"`+m[2])
	}
	return rules, nil
}

// confAnchors are pf.conf's wildcard anchor calls, in its order, read as
// pfctl's lexer reads the text: a # outside quotes starts a comment, to
// the end of the line. Anything it can't read for sure refuses: a
// backslash anywhere (pfctl joins the lines at a backslash before a
// newline, in a comment too), a quote left open at the end of a line,
// and any line that isn't blank, a comment, `load anchor "<name>" from
// "<path>"` or `<kind> "<name>/*"` alone (a macro, an include, a rule,
// an option, a table, an inline anchor: what each loads into the main
// ruleset, and where pfctl prints it, isn't read here).
func confAnchors(conf []byte) ([]confAnchor, error) {
	if i := strings.IndexByte(string(conf), '\\'); i >= 0 {
		return nil, fmt.Errorf("pf.conf has a backslash (line %d): pfctl joins lines at one, comments included, which isn't read here", 1+strings.Count(string(conf[:i]), "\n"))
	}
	var calls []confAnchor
	for n, l := range strings.Split(string(conf), "\n") {
		quoted := false
		for i, r := range l {
			if r == '"' {
				quoted = !quoted
			}
			if r == '#' && !quoted {
				l = l[:i]
				break
			}
		}
		if quoted {
			return nil, fmt.Errorf("pf.conf line %d leaves a quote open: %q", n+1, l)
		}
		l = strings.Trim(l, " \t")
		m := confWildcard.FindStringSubmatch(l)
		switch {
		case l == "" || confLoad.MatchString(l):
		case m != nil:
			calls = append(calls, confAnchor{m[1], m[2]})
		default:
			return nil, fmt.Errorf("pf.conf line %d (%q) isn't a wildcard anchor call alone, a load anchor or a comment: "+
				"which of pfctl -n's rules are the main ruleset's can't be told for sure", n+1, l)
		}
	}
	return calls, nil
}

// apply loads the skip and the stock rules, pf.conf's text as pre checked
// it (Conf), then journals that text and what the load left in pf's main
// rules, nat rules and skipped interfaces (learnt). If
// any of that can't be read or journaled, the undo never learns it, and
// fails LEFT; when apply itself fails before that, it journals why
// (Failed), and the LEFT says so.
func (a *pfSkipAction) apply(ctx context.Context, h *host, learnt func(json.RawMessage) error) error {
	fail := func(err error) error {
		params, merr := json.Marshal(pfSkipAction{Iface: a.Iface, Failed: err.Error()})
		if merr == nil {
			merr = learnt(params)
		}
		return errors.Join(err, merr)
	}
	if a.Conf == nil {
		return fail(errors.New("no pf.conf text the pre-check checked, before any load"))
	}
	argv := []string{pfctlPath, "-f", "-"}
	out := h.run(ctx, argv, append([]byte(a.line()+"\n"), a.Conf...))
	h.saveOutput(fmt.Sprintf("actions/pf-skip-%d.load", time.Now().UnixNano()), argv, out)
	if err := checked(out); err != nil {
		return fail(fmt.Errorf("the load failed: pfctl -f -: %w", err))
	}
	rules, nat, skips, err := h.pfLoaded(ctx)
	if err != nil {
		return fail(fmt.Errorf("reading pf after the load failed: %w", err))
	}
	params, err := json.Marshal(pfSkipAction{Iface: a.Iface, Conf: a.Conf, Loaded: true, Rules: rules, Nat: nat, Skips: skips})
	if err != nil {
		return err
	}
	return learnt(params)
}

// undo decides by the skipped interfaces against the baseline (which pre
// required to be pf.conf's, with nothing skipped), never by the name: the
// kernel's prefix rule lists `set skip on lo` as lo0. In a later boot it
// loads nothing (that boot isn't the run's to change): skipped as at the
// baseline, the change went with the boot; otherwise it fails, so the run
// isn't reset by the reboot. A read before any load that fails names each
// surface with why, and loads nothing. In the run's boot it never takes
// the skip for gone unless pf listed it after the run's load and lists it
// no longer (another app's load took it away: a reboot would make this a
// later boot); so it fails LEFT, loading nothing, when the load's outcome
// was never journaled (the load may have run: it failed, the helper died,
// or reading pf after it failed), and when the journal holds no checked
// text (Conf) to reload. Each load is that text on pfctl's stdin, never
// the file as it is by then. It reloads only while pf's main rules, nat rules and skipped interfaces are all still what the
// run's load left: otherwise another app has loaded its own ruleset
// since, perhaps with its own skips, and loading pf.conf would wipe it,
// so it fails without loading. A skip pf never listed, even right after
// the load, can't be shown gone: it reloads once and fails LEFT, and the
// reboot that clears it closes the run. Otherwise it loads once, and a
// second time only when the skip alone still differs from the baseline,
// pf still lists the run's skip and lists no skip that is neither the
// baseline's nor the run's (with rules or nat differing too, or another
// app's skips listed, another load can't help, and would wipe a ruleset
// loaded in between), and decides on the read after the last load
// (pfRead, the same read), each failure saying whether each load failed:
// the run's skip still listed is REBOOT (errPfSurvivedReload); skips of
// another app's, loaded after the undo's load, are LEFT with what to do
// about that app, and skips that can't be read are LEFT, a reboot
// clearing any of the run's; the restore's comparison judges the rest.
// What it can't tell from its own load: another app's that left exactly
// the same rules, nat and skips (on a Mac whose pfctl marks no skipped
// interface, any skips look the same: there it reloads once over such a
// ruleset and fails LEFT), or one that lands between its check and its
// reload. That ruleset is replaced by pf.conf's, and the comparison can't
// see it went (doc.go). Nor whose a skip is: another app's skip on the
// run's interface, with rules or nat of its own, loaded after the undo's
// load, is REBOOT, and its text says what to do when the restore after
// the reboot still lists it.
func (a *pfSkipAction) undo(ctx context.Context, h *host, laterBoot bool) (string, error) {
	switch {
	case h.baseline == nil && laterBoot:
		return "", errors.New("no baseline to compare pf with, in a later boot than the run's: nothing loaded; reboot, or devicetest restore -forget")
	case h.baseline == nil:
		return "", errors.New("no baseline to compare pf with: nothing loaded; reboot, then devicetest restore")
	}
	skips, err := h.readSurface(ctx, "pf-skip")
	switch {
	case err != nil && laterBoot:
		return "", fmt.Errorf("pf can't be read before any load (pf-skip: %v), in a later boot than the run's: nothing loaded; "+
			"reboot, or devicetest restore -forget", err)
	case err != nil:
		return "", fmt.Errorf("pf can't be read before any load (pf-skip: %v): nothing loaded; %s", err, nextPfUnproven)
	}
	base := h.baseline.Lines["pf-skip"]
	switch {
	case laterBoot && slices.Equal(skips, base):
		return "gone with its boot: pf skips what it did at the baseline", nil
	case laterBoot:
		return "", fmt.Errorf("pf skips %v, not the baseline's %v, in a later boot than the run's: nothing loaded in a boot the run never touched; reboot, or devicetest restore -forget", skips, base)
	case !a.Loaded:
		why := "the helper stopped before journaling it, or the journal write failed"
		if a.Failed != "" {
			why = a.Failed
		}
		return "", fmt.Errorf("what the load of %q left in pf was never journaled (%s), "+
			"so this run's ruleset can't be told from another app's, nor its skip shown gone: nothing loaded; %s", a.line(), why, nextPfUnproven)
	case slices.Equal(skips, base) && !slices.Equal(a.Skips, base):
		return "nothing to do: pf skips what it did at the baseline (the skip was gone already)", nil
	case len(a.Conf) == 0:
		return "", fmt.Errorf("the journal holds no pf.conf text the pre-check checked, so there is nothing to reload: nothing loaded; %s", nextPfUnproven)
	}
	rules, nat, _, err := h.pfLoaded(ctx)
	if err != nil {
		return "", fmt.Errorf("pf can't be read before any load (%v): nothing loaded; %s", err, nextPfUnproven)
	}
	if !slices.Equal(rules, a.Rules) || !slices.Equal(nat, a.Nat) || !slices.Equal(skips, a.Skips) {
		return "", fmt.Errorf("pf skips %v, but its rules, nat or skips aren't the ones this run's load set: another ruleset was loaded since, "+
			"and loading %s would wipe it, so nothing was loaded: %s", skips, pfConfPath, nextPfOtherRuleset)
	}
	if slices.Equal(a.Skips, base) {
		out := h.load(ctx, a.Conf)
		return "", fmt.Errorf("pf listed no skipped interface even right after this run's load of %q, so whether that skip is gone can't be read "+
			"(loaded %s once: %v): %s", a.line(), checkedConf, nilOr(checked(out), "ok"), nextPfUnproven)
	}
	return a.reload(ctx, h, base)
}

// reload is the undo's loads of Conf, once and, when only the
// run's skip still differs and no other skip is listed, twice, and its
// decision on the read after the last load (undo's doc).
func (a *pfSkipAction) reload(ctx context.Context, h *host, base []string) (string, error) {
	loads := []string{loadStatus(h.load(ctx, a.Conf))}
	r := h.readControls(ctx)
	if len(r.unreadable) == 0 && slices.Equal(r.differ, []string{"pf-skip"}) && a.ownSkipListed(r.skips, base) && a.noOtherSkip(r.skips, base) {
		loads = append(loads, loadStatus(h.load(ctx, a.Conf)))
		r = h.readControls(ctx)
	}
	did := fmt.Sprintf("%s (%s)", [...]string{"once", "twice"}[len(loads)-1], strings.Join(loads, ", then "))
	switch {
	case len(r.differ) == 0 && len(r.unreadable) == 0:
		return "loaded " + checkedConf, nil
	case slices.Contains(r.unreadable, "pf-skip"):
		return "", fmt.Errorf("after loading %s %s, %s: whether this run's skip is gone can't be told: %s", checkedConf, did, r, nextPfUnproven)
	case a.ownSkipListed(r.skips, base):
		next := nextPfReload
		if slices.Contains(r.differ, "pf-rules") || slices.Contains(r.differ, "pf-nat") {
			next += "; if the restore after the reboot still lists this skip, another app loads it: devicetest restore -forget"
		}
		return "", fmt.Errorf("%w %s; pf skips %v; %s: %s", errPfSurvivedReload, did, r.skips, r, next)
	case slices.Contains(r.differ, "pf-skip"):
		return "", fmt.Errorf("this run's skip %v is gone, but pf skips %v, loaded after the undo's load of %s %s: %s: %s",
			a.Skips, r.skips, checkedConf, did, r, nextPfOtherRuleset)
	}
	return "", fmt.Errorf("the skip is gone, but %s after loading %s %s: "+
		"pf.conf may have changed before the run without being loaded, or another app loaded a ruleset in between: %s", r, checkedConf, did, nextPfReload)
}

// ownSkipListed says pf, skipping now, still lists a skip this run's load
// left that the baseline didn't have.
func (a *pfSkipAction) ownSkipListed(now, base []string) bool {
	return slices.ContainsFunc(a.Skips, func(s string) bool { return slices.Contains(now, s) && !slices.Contains(base, s) })
}

// noOtherSkip says every skip pf lists now was the baseline's or this
// run's.
func (a *pfSkipAction) noOtherSkip(now, base []string) bool {
	return !slices.ContainsFunc(now, func(s string) bool { return !slices.Contains(base, s) && !slices.Contains(a.Skips, s) })
}

// load loads conf, pf.conf's text as the pre-check read it (never the
// file as it is now), its output saved, and beats.
func (h *host) load(ctx context.Context, conf []byte) output {
	argv := []string{pfctlPath, "-f", "-"}
	out := h.run(ctx, argv, conf)
	h.saveOutput(fmt.Sprintf("actions/pf-skip-%d.restore", time.Now().UnixNano()), argv, out)
	h.beat()
	return out
}

// loadStatus says whether a load of /etc/pf.conf failed, and why.
func loadStatus(out output) string {
	if err := checked(out); err != nil {
		return "failed: " + err.Error()
	}
	return "ok"
}

// pfLoaded reads what loading a ruleset sets that the undo goes by: pf's
// main rules, nat rules and skipped interfaces; the error names each that
// can't be read, with why.
func (h *host) pfLoaded(ctx context.Context) (rules, nat, skips []string, err error) {
	var why []string
	read := func(name string) []string {
		now, err := h.readSurface(ctx, name)
		if err != nil {
			why = append(why, name+": "+err.Error())
		}
		return now
	}
	rules, nat, skips = read("pf-rules"), read("pf-nat"), read("pf-skip")
	if len(why) > 0 {
		err = errors.New(strings.Join(why, "; "))
	}
	return rules, nat, skips, err
}

// nilOr is err's text, or ok when err is nil.
func nilOr(err error, ok string) string {
	if err == nil {
		return ok
	}
	return err.Error()
}

// rootFile checks path is a regular file of root's that no one else may
// write.
func rootFile(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || !ok || st.Uid != 0 || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s: not a regular file only root may write", path)
	}
	return nil
}

// readSurface reads one surface now.
func (h *host) readSurface(ctx context.Context, name string) ([]string, error) {
	for _, sf := range h.surfaceList() {
		if sf.name == name && sf.norm != nil {
			return sf.norm(h.run(ctx, sf.argv, nil))
		}
	}
	return nil, fmt.Errorf("no surface %q", name)
}

// pfRead is the undo's read of pfConfControls after a load: those that
// differ from the baseline, those that can't be read (each with why), and
// pf's skips as read, so the read that decides is the one it names.
type pfRead struct {
	differ, unreadable []string
	why                []string
	skips              []string
}

// readControls reads pfConfControls now, against the baseline.
func (h *host) readControls(ctx context.Context) pfRead {
	var r pfRead
	for _, n := range pfConfControls {
		now, err := h.readSurface(ctx, n)
		switch {
		case err != nil:
			r.unreadable = append(r.unreadable, n)
			r.why = append(r.why, n+": "+err.Error())
		case !slices.Equal(now, h.baseline.Lines[n]):
			r.differ = append(r.differ, n)
		}
		if n == "pf-skip" && err == nil {
			r.skips = now
		}
	}
	return r
}

// String says what differs from the baseline, apart from what can't be
// read.
func (r pfRead) String() string {
	var parts []string
	if len(r.differ) > 0 {
		parts = append(parts, fmt.Sprintf("%v differ from the baseline", r.differ))
	}
	if len(r.unreadable) > 0 {
		parts = append(parts, fmt.Sprintf("%v can't be read (%s)", r.unreadable, strings.Join(r.why, "; ")))
	}
	return strings.Join(parts, ", and ")
}
