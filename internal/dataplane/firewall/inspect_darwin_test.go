package firewall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// The fixtures in testdata/pfctl are pfctl's listings as the guard reads
// them; no test here runs pfctl. Those named recorded-* are a Mac's
// (the 2026-10-24 device run; recorded-interfaces-v-lo0-skip.txt is the
// 2026-11-30 one on macOS 26, the stdout of `pfctl -s Interfaces -v`
// after `set skip on lo0`, unedited), byte for byte but for what would
// identify it: References' tokens are other values
// of the same width, and the exempt table keeps its layout with
// documentation prefixes in place of the real ones. The missing anchor's
// and the missing table's answers were read with stdout and stderr
// together, ALTQ chatter filtered out; every other listing is stdout
// alone (the ALTQ chatter came on stderr).
// The rest are built for what no device has printed: a rule per kind the
// guard can load (an upstream's included), skipped interfaces, a bypassed
// main ruleset, References in other layouts, listings cut or out of
// order. Their rules are the guard's own as the fake pf lists them
// (fakeExpand: one rule per list item, ICMPv6 types by name, `port =
// 53`), the `-v` counters and "Inserted" lines laid out as the recorded
// ones (some pfctl versions add "State Creations").
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "pfctl", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseVerboseRules(t *testing.T) {
	rules, err := parseVerboseRules(fixture(t, "rules-v.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// The guard's rules for exempt(t), as pfctl lists them.
	want := fakeExpandAll(guardRules("utun7", upstreamTargets(exempt(t))))
	var texts []string
	for _, r := range rules {
		texts = append(texts, r.Text)
		if !r.Counted || r.Chain != "" {
			t.Errorf("rule %+v", r)
		}
	}
	if !slices.Equal(texts, want) {
		t.Fatalf("rules:\n%s\nwant:\n%s", strings.Join(texts, "\n"), strings.Join(want, "\n"))
	}
	if r := rules[1]; r.Evaluations != 5120 || r.Packets != 4210 || r.Bytes != 612344 || r.States != 0 {
		t.Errorf("the utun's counters: %+v", r)
	}
	if r := rules[len(rules)-1]; r.Text != "block return out quick inet6 all" || r.Packets != 9 || r.Bytes != 756 || r.Evaluations != 852 {
		t.Errorf("the block's counters: %+v", r)
	}

	for name, n := range map[string]int{"rules-v-state-creations.txt": 3, "rules-vv-numbered.txt": 2} {
		rules, err := parseVerboseRules(fixture(t, name))
		if err != nil || len(rules) != n {
			t.Errorf("%s: %d rules, %v; want %d", name, len(rules), err, n)
			continue
		}
		for _, r := range rules {
			if !strings.HasPrefix(r.Text, "pass out quick") || !r.Counted || r.Evaluations == 0 {
				t.Errorf("%s: %+v", name, r)
			}
		}
	}

	// A listing with a line the parser can't read is unreadable as a
	// whole, naming the line: half a listing could hide the rule that
	// matters.
	for name, want := range map[string]string{
		"rules-v-truncated-counters.txt": "line 5",
		"rules-v-not-a-rule.txt":         "line 4: not a rule",
		"rules-no-counters.txt":          "line 2: a rule without counters",
	} {
		if rules, err := parseVerboseRules(fixture(t, name)); err == nil || !strings.Contains(err.Error(), want) || rules != nil {
			t.Errorf("%s: %d rules, %v; want an error with %q", name, len(rules), err, want)
		}
	}
	if _, err := parseVerboseRules([]byte("pass out quick inet6 all no state\n")); err == nil {
		t.Error("a last rule without counters read")
	}
}

// fakeExpandAll is the fake pf's listing of rules.
func fakeExpandAll(rules []guardRule) []string {
	var out []string
	for _, r := range rules {
		out = append(out, fakeExpand(r.text)...)
	}
	return out
}

// TestTheOtherFixturesParse runs the guard's other parsers over their
// built fixtures.
func TestTheOtherFixturesParse(t *testing.T) {
	if refs, understood := parseReferences(pfOutput{stdout: fixture(t, "references-odd.txt")}); understood || len(refs) != 0 {
		t.Errorf("references-odd: %+v, %v", refs, understood)
	}
	table, err := parseTable(fixture(t, "table-show.txt"))
	if err != nil || !slices.Equal(table, pfxs("2001:db8:e::9/128", "2001:db8:d0::/48", "fe80::/10", "ff02::/16")) {
		t.Errorf("table: %v, %v", table, err)
	}
	if hooked(fixture(t, "main-bypassed.txt")) != hookBypassed {
		t.Error("a bypassed main ruleset misread")
	}
	if got := skipped(fixture(t, "interfaces-v.txt"), ""); !slices.Equal(got, []string{"utun7"}) {
		t.Errorf("skipped %q", got)
	}
}

// TestTheRecordedListingsParse runs every parser of the guard and of its
// snapshot over what a Mac printed: the guard's anchor (rules as `-s
// rules` lists them, which saneRules accepts as the rules the guard loads,
// and with counters, an unparseable line making them unreadable; empty;
// missing), its table (listed; missing), `-s info` both ways, the main
// ruleset, the anchors under com.apple with and without the guard's,
// `-s Interfaces -v`, and References with references and without.
func TestTheRecordedListingsParse(t *testing.T) {
	listed, err := readLines(fixture(t, "recorded-guard-rules.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// That device's run had no IPv6 upstream.
	if err := saneRules(listed, "utun4", nil); err != nil {
		t.Errorf("saneRules: %v", err)
	}
	if fake := fakeExpandAll(guardRules("utun4", nil)); !slices.Equal(fake, listed) {
		t.Errorf("the fake lists the guard's rules unlike a Mac:\n%s\nwant:\n%s", strings.Join(fake, "\n"), strings.Join(listed, "\n"))
	}

	rules, err := parseVerboseRules(fixture(t, "recorded-guard-rules-v.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, r := range rules {
		texts = append(texts, r.Text)
		if !r.Counted || r.Chain != "" {
			t.Errorf("rule %+v", r)
		}
	}
	if !slices.Equal(texts, listed) {
		t.Errorf("-v rules:\n%s\nwant:\n%s", strings.Join(texts, "\n"), strings.Join(listed, "\n"))
	}
	if r := rules[0]; r.Evaluations != 3468 || r.Packets != 16 || r.Bytes != 1152 || r.States != 0 {
		t.Errorf("lo0's counters: %+v", r)
	}
	if r := rules[1]; r.Evaluations != 2066 || r.Packets != 10 || r.Bytes != 8142 {
		t.Errorf("the utun's counters: %+v", r)
	}
	odd := append(fixture(t, "recorded-guard-rules-v.txt"), "pfctl: DIOCGETRULE: Device busy\n"...)
	if rules, err := parseVerboseRules(odd); err == nil || !strings.Contains(err.Error(), "line 25: not a rule") || rules != nil {
		t.Errorf("an unparseable line: %d rules, %v", len(rules), err)
	}
	if rules, err := parseVerboseRules(fixture(t, "recorded-guard-rules-v-empty.txt")); err != nil || len(rules) != 0 {
		t.Errorf("an empty anchor: %v, %v", rules, err)
	}
	if missing := fixture(t, "recorded-anchor-missing.txt"); !AnchorMissing(missing) || !AnchorMissing(append([]byte(altq), missing...)) {
		t.Error("the missing anchor's answer misread")
	}

	table, err := parseTable(fixture(t, "recorded-table-show.txt"))
	if err != nil || !slices.Equal(table, pfxs("2001:db8:10::/47", "2001:db8:12::/48", "2001:db8:1f0b:1::/64", "2001:db8:1f0b:2::/63",
		"2001:db8:1f0b:4::/62", "fc00::/8", "fd00::/9", "fdc0::/10", "fe80::/10", "ff00::/8")) {
		t.Errorf("table: %v, %v", table, err)
	}
	if !noTable(fixture(t, "recorded-table-missing.txt")) {
		t.Error("the missing table's answer misread")
	}

	if on, err := ParsePfEnabled(fixture(t, "recorded-info-enabled.txt")); err != nil || !on {
		t.Errorf("info, enabled: %v, %v", on, err)
	}
	if on, err := ParsePfEnabled(fixture(t, "recorded-info-disabled.txt")); err != nil || on {
		t.Errorf("info, disabled: %v, %v", on, err)
	}
	if main := fixture(t, "recorded-main.txt"); hooked(main) != hookOK || !slices.Equal(mainUpToHook(main), stockMain) {
		t.Errorf("the main ruleset: %v, %q", hooked(main), mainUpToHook(main))
	}
	for _, name := range []string{"recorded-anchors-guarded.txt", "recorded-anchors-stock.txt"} {
		if got, err := anchorsBefore(pfOutput{stdout: fixture(t, name)}, nil); err != nil || len(got) != 0 {
			t.Errorf("%s: anchors before %q, %v", name, got, err)
		}
	}
	if got, err := SkippedNames(fixture(t, "recorded-interfaces-v.txt")); err != nil || len(got) != 0 {
		t.Errorf("skipped %q, %v", got, err)
	}
	if got, err := SkippedNames(fixture(t, "recorded-interfaces-v-lo0-skip.txt")); err != nil || !slices.Equal(got, []string{"lo0"}) {
		t.Errorf("skipped after `set skip on lo0`: %q, %v, want lo0 alone", got, err)
	}

	refs, understood := parseReferences(pfOutput{stdout: fixture(t, "recorded-references.txt")})
	if !understood || !slices.Equal(refs, []pfReference{{32755, 10000000000000000008}, {659, 10000000000000000015}}) {
		t.Errorf("references: %+v, %v", refs, understood)
	}
	if refs, understood := parseReferences(pfOutput{stdout: fixture(t, "recorded-references-none.txt")}); !understood || len(refs) != 0 {
		t.Errorf("no references: %+v, %v", refs, understood)
	}
}

// A Mac lists `set skip on lo0` as "lo0 (skip)"
// (recorded-interfaces-v-lo0-skip.txt), and the guard and the kill switch
// both read the listing as it is: that skip alone, which they allow, since
// lo0's packets pass their anchors anyway; the same listing with en0
// marked too fails both, naming en0.
func TestTheRecordedSkipListingIsReadAsListed(t *testing.T) {
	listing := fixture(t, "recorded-interfaces-v-lo0-skip.txt")
	withEn0 := []byte(strings.Replace(string(listing), "\nen0\n", "\nen0 (skip)\n", 1))
	for _, c := range []struct {
		name    string
		listing []byte
		want    []string
		allowed bool
	}{
		{"lo0 skipped is allowed", listing, []string{"lo0"}, true},
		{"en0 skipped too fails", withEn0, []string{"en0", "lo0"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.pf.interfaces = c.listing
			g := r.guard()
			b, err := g.readBypass(context.Background())
			if err != nil || !slices.Equal(b.skipped, c.want) || len(b.before) != 0 {
				t.Fatalf("readBypass: %+v, %v, want skipped %q alone", b, err, c.want)
			}
			err = g.Apply(context.Background(), exempt(t))
			if c.allowed && err != nil {
				t.Errorf("guard Apply: %v, want none", err)
			}
			if !c.allowed && (err == nil || !strings.Contains(err.Error(), "pf skips en0 (`set skip on`)")) {
				t.Errorf("guard Apply: %v, want it to name en0 alone", err)
			}

			k := r.killSwitch()
			err = k.Apply(context.Background(), downRules(t))
			if c.allowed && err != nil {
				t.Errorf("kill switch Apply: %v, want none", err)
			}
			if !c.allowed && (!errors.Is(err, ErrKillSwitchOverridden) || !strings.Contains(err.Error(), "pf skips en0 (`set skip on`)")) {
				t.Errorf("kill switch Apply: %v, want it to name en0 alone", err)
			}
		})
	}
}

// readOnly says whether every pfctl run since the last forget was a
// listing: `-s <what>` (with -v), or a table's `-T show`, in an anchor or
// not. Anything else (a load, -E, -X, -F, -k, -z zeroing the counters)
// changes pf.
func readOnly(f *fakePF) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	listing := func(args []string) bool {
		if len(args) >= 2 && args[0] == "-a" {
			args = args[2:]
		}
		switch {
		case len(args) == 2 && args[0] == "-s":
			return true
		case len(args) == 3 && args[0] == "-s" && args[2] == "-v":
			return true
		case len(args) == 4 && args[0] == "-t" && args[2] == "-T" && args[3] == "show":
			return true
		}
		return false
	}
	for _, c := range f.calls {
		if !listing(c) {
			return fmt.Errorf("inspecting ran pfctl %s", strings.Join(c, " "))
		}
	}
	if len(f.calls) == 0 {
		return errors.New("inspecting ran no pfctl at all")
	}
	return nil
}

func TestInspectReadsTheGuardAsPfListsIt(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()

	// No guard yet: pf off, no anchor, no record. Not unreadable: nothing
	// there.
	r.pf.forget()
	got := r.guard().inspect(ctx)
	if got.Unreadable != "" || got.Present || got.Rules != nil || got.RulesUnreadable != "" || got.Exempt != nil || got.ExemptUnreadable != "" {
		t.Fatalf("before: %+v", got)
	}
	if pf := got.PF; pf == nil || pf.Enabled || pf.EnabledUnreadable != "" || pf.GuardCheck != "hooked" || pf.Reference == nil || pf.Reference.Recorded ||
		!slices.Equal(pf.MainRules, stockMain) {
		t.Fatalf("before: pf %+v", got.PF)
	}
	if err := readOnly(r.pf); err != nil {
		t.Fatal(err)
	}

	g := r.guard()
	e := exempt(t)
	if err := g.Apply(ctx, e); err != nil {
		t.Fatal(err)
	}
	refs := r.pf.references()
	if len(refs) != 1 {
		t.Fatalf("references %v", refs)
	}
	r.pf.set(func(f *fakePF) { f.hits = map[int]uint64{1: 4210, rulesFor - 1: 9} })
	r.pf.forget()
	got = g.inspect(ctx)
	if err := readOnly(r.pf); err != nil {
		t.Fatal(err)
	}
	if got.Unreadable != "" || !got.Present || got.RulesUnreadable != "" || got.ExemptUnreadable != "" || got.Where != "pf anchor com.apple/000.thinkpol" {
		t.Fatalf("applied: %+v", got)
	}
	var texts []string
	for _, rule := range got.Rules {
		texts = append(texts, rule.Text)
	}
	if !slices.Equal(texts, r.pf.anchor(GuardAnchor).rules) || len(texts) != rulesFor {
		t.Fatalf("rules %q", texts)
	}
	if got.Rules[1].Packets != 4210 || got.Rules[rulesFor-1].Packets != 9 || got.Rules[rulesFor-1].Bytes != 9*84 || got.Rules[0].Packets != 0 {
		t.Errorf("counters %+v", got.Rules)
	}
	if !slices.Equal(got.Exempt, tableOf(r.pf.anchor(GuardAnchor), exemptTable)) || len(got.Exempt) < 3 {
		t.Errorf("exempt %v", got.Exempt)
	}
	want := routetable.PFReferenceReport{Recorded: true, Pid: refs[0].pid, Held: true}
	if pf := got.PF; !pf.Enabled || pf.GuardCheck != "hooked" || len(pf.Skipped) != 0 || len(pf.AnchorsBefore) != 0 || pf.Reference == nil || *pf.Reference != want ||
		pf.EnabledUnreadable != "" || pf.GuardCheckUnreadable != "" || pf.ReferenceUnreadable != "" || got.PresentUnknown {
		t.Fatalf("applied: pf %+v, reference %+v", got.PF, got.PF.Reference)
	}

	// A References listing the guard can't read: the record is shown,
	// whether pf holds it is unreadable, never guessed.
	r.pf.set(func(f *fakePF) { f.oddReferences = true })
	if ref := g.inspect(ctx).PF.Reference; ref == nil || !ref.Recorded || ref.Held || !strings.Contains(ref.HeldUnreadable, "can't read") {
		t.Fatalf("an odd References listing: %+v", ref)
	}
	r.pf.set(func(f *fakePF) { f.oddReferences = false })

	// Someone turns pf off and bypasses the hook: the snapshot shows it,
	// with the main ruleset's lines up to the hook, every skipped name
	// (lo0 and the utun too: recorded, not judged), the reference recorded
	// but no longer held.
	r.pf.disable()
	r.pf.set(func(f *fakePF) {
		f.main = append([]string{"pass out quick all"}, stockMain...)
		f.skip = []string{"en0", "lo0", "utun7"}
	})
	got = g.inspect(ctx)
	if pf := got.PF; pf.Enabled || pf.GuardCheck != "bypassed" || !slices.Equal(pf.Skipped, []string{"en0", "lo0", "utun7"}) ||
		!slices.Equal(pf.MainRules, append([]string{"pass out quick all"}, stockMain...)) || !pf.Reference.Recorded || pf.Reference.Held {
		t.Fatalf("disabled: pf %+v, reference %+v", got.PF, got.PF.Reference)
	}

	// An anchor whose listing has a line the parser can't read.
	saved := r.pf.anchor(GuardAnchor)
	odd := saved.clone()
	odd.rules = append(odd.rules, "pfctl: DIOCGETRULE: Device busy")
	r.pf.setAnchor(GuardAnchor, odd)
	if got = g.inspect(ctx); !strings.Contains(got.RulesUnreadable, "not a rule") || got.Rules != nil || got.Present || !got.PresentUnknown {
		t.Fatalf("an odd listing: %+v", got)
	}
	r.pf.setAnchor(GuardAnchor, saved)

	// A record of an earlier boot holds nothing.
	r.pf.set(func(f *fakePF) { f.main, f.skip = stockMain, nil })
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	r.writeRecord(t, "boot 00000000-0000-4000-8000-000000000000\ntoken 9000000000000000001 pid 4001\n")
	got = g.inspect(ctx)
	if got.Present || got.Rules != nil || got.PF.Reference == nil || !got.PF.Reference.Stale || got.PF.Reference.Recorded {
		t.Fatalf("closed, an old record: %+v, reference %+v", got, got.PF.Reference)
	}
}

func TestInspectMakesNoRecordDirectory(t *testing.T) {
	r := newRig(t)
	r.dir = filepath.Join(r.dir, "not-yet")
	got := r.guard().inspect(context.Background())
	if got.PF.Reference == nil || got.PF.Reference.Recorded || got.PF.ReferenceUnreadable != "" {
		t.Fatalf("%+v", got.PF.Reference)
	}
	if _, err := os.Stat(r.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inspecting made %s: %v", r.dir, err)
	}
}

// noPfctl is a host without pfctl.
type noPfctl struct{ pfctl }

func (noPfctl) run(context.Context, []byte, ...string) (pfOutput, error) {
	return pfOutput{}, fmt.Errorf("%w: /sbin/pfctl: no such file", errNoPfctl)
}

func TestInspectWithoutPfctlSaysSo(t *testing.T) {
	g := newIPv6Guard(noPfctl{}, newRig(t).store(), 0, ownAddrs)
	got := g.inspect(context.Background())
	if !strings.Contains(got.Unreadable, "no such file") || got.Present || got.PF != nil || got.Where == "" {
		t.Fatalf("%+v", got)
	}
}

// TestInspectReadsTheRecordWithoutQuotingIt: only a record of another
// boot is stale; one without a boot line, a body that isn't one token
// line, or a symlink is unreadable, in words that never quote the record
// (it may hold a token).
func TestInspectReadsTheRecordWithoutQuotingIt(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	const token = "9000000000000000001"
	for name, c := range map[string]struct {
		content string
		stale   bool
		why     staleWhy
	}{
		"another boot":      {"boot 00000000-0000-4000-8000-000000000000\ntoken " + token + " pid 4001\n", true, ""},
		"no boot line":      {"token " + token + " pid 4001\n", false, staleNoBoot},
		"a body unreadable": {"boot " + thisBoot + "\ntoken " + token + " pid four\n", false, staleBody},
	} {
		r.writeRecord(t, c.content)
		ref, why := r.guard().inspectReference(ctx, "guard")
		switch {
		case c.stale && (ref == nil || !ref.Stale || why != ""):
			t.Errorf("%s: %+v, %q", name, ref, why)
		case !c.stale && (ref != nil || why != "the guard's record: "+string(c.why)):
			t.Errorf("%s: %+v, %q", name, ref, why)
		case strings.Contains(why, token):
			t.Errorf("%s: the token in %q", name, why)
		}
	}
	path := filepath.Join(r.dir, tokenRecord)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(r.dir, "elsewhere"), path); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{"guard", "kill switch"} {
		want := "the " + owner + "'s record: not a regular file (a symlink or a fifo is never the " + owner + "'s)"
		if ref, why := r.guard().inspectReference(ctx, owner); ref != nil || why != want {
			t.Errorf("a symlink, %s: %+v, %q", owner, ref, why)
		}
	}
}

// TestInspectReferenceByPidAlone: a record by pid alone is held when pf
// lists one reference for that pid, unreadable when it lists more.
func TestInspectReferenceByPidAlone(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.writeRecord(t, "boot "+thisBoot+"\ntoken unknown pid 4321\n")
	ref, why := r.guard().inspectReference(ctx, "guard")
	if why != "" || ref == nil || !ref.Recorded || !ref.PidOnly || ref.Held || ref.HeldUnreadable != "" {
		t.Fatalf("no reference listed: %+v, %q", ref, why)
	}
	r.pf.set(func(f *fakePF) { f.refs = append(f.refs, fakeRef{pfToken{value: 11, pid: 4321}, "pfctl"}) })
	if ref, _ = r.guard().inspectReference(ctx, "guard"); !ref.Held || ref.HeldUnreadable != "" {
		t.Fatalf("one listed: %+v", ref)
	}
	r.pf.set(func(f *fakePF) { f.refs = append(f.refs, fakeRef{pfToken{value: 12, pid: 4321}, "pfctl"}) })
	if ref, _ = r.guard().inspectReference(ctx, "guard"); ref.Held || !strings.Contains(ref.HeldUnreadable, "2 references") {
		t.Fatalf("two listed: %+v", ref)
	}
}

func TestParseReferencesTakesSpacedNamesAndRefusesOddLines(t *testing.T) {
	refs, understood := parseReferences(pfOutput{stdout: fixture(t, "references-spaced.txt")})
	if !understood || !slices.Equal(refs, []pfReference{{618, 9813589183660731843}, {702, 9000000000000000015}, {4130, 9000000000000000008}}) {
		t.Fatalf("%v, %v", refs, understood)
	}
	odd := append(fixture(t, "recorded-references.txt"), "a line pfctl never printed\n"...)
	if _, understood := parseReferences(pfOutput{stdout: odd}); understood {
		t.Fatal("a listing with a line it can't place understood")
	}
}

func TestACutOrOverflowingListingIsUnreadable(t *testing.T) {
	long := "pass out quick inet6 all no state " + strings.Repeat("x", 1<<20) + "\n"
	if _, err := parseVerboseRules([]byte(long)); err == nil || !strings.Contains(err.Error(), "cut") {
		t.Errorf("a cut listing: %v", err)
	}
	over := "pass out quick inet6 all no state\n  [ Evaluations: 18446744073709551616  Packets: 0  Bytes: 0  States: 0 ]\n"
	if _, err := parseVerboseRules([]byte(over)); err == nil || !strings.Contains(err.Error(), "doesn't fit") {
		t.Errorf("a counter past uint64: %v", err)
	}
	if _, understood := parseReferences(pfOutput{stdout: []byte("TOKENS:\nPID TOKEN\n" + strings.Repeat("y", 1<<20) + "\n")}); understood {
		t.Error("a cut References listing understood")
	}
}

// TestInspectReadsTheKillSwitchAsPfListsIt: before the kill switch,
// nothing there; applied, the anchor's rules as pfctl lists them with
// their counters, its tables' sizes, pf on and the kill switch's own
// reference held (not the guard's); pf turned off, both said; an
// unparseable listing unreadable; closed, nothing there again. Every
// pfctl run is a listing.
func TestInspectReadsTheKillSwitchAsPfListsIt(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()

	r.pf.forget()
	got := r.killSwitch().inspect(ctx)
	if got.Unreadable != "" || got.Present || got.PresentUnknown || got.Rules != nil || got.RulesUnreadable != "" || got.Sets != nil ||
		got.Where != "pf anchor com.apple/001.thinkpol-killswitch" {
		t.Fatalf("before: %+v", got)
	}
	if pf := got.PF; pf == nil || pf.Enabled || pf.EnabledUnreadable != "" || pf.Reference == nil || pf.Reference.Recorded || pf.ReferenceUnreadable != "" {
		t.Fatalf("before: pf %+v", got.PF)
	}
	if err := readOnly(r.pf); err != nil {
		t.Fatal(err)
	}

	// The guard holds pf on too, by a reference of its own: the report
	// names the kill switch's.
	if err := r.guard().Apply(ctx, exempt(t)); err != nil {
		t.Fatal(err)
	}
	guardRefs := r.pf.references()
	k := r.killSwitch()
	if err := k.Apply(ctx, upRules(t)); err != nil {
		t.Fatal(err)
	}
	var ksRef pfToken
	for _, ref := range r.pf.references() {
		if !slices.Contains(guardRefs, ref) {
			ksRef = ref
		}
	}
	listed := r.pf.anchor(KillSwitchAnchor).rules
	r.pf.set(func(f *fakePF) { f.hits = map[int]uint64{1: 3000, len(listed) - 1: 7} })
	r.pf.forget()
	got = r.killSwitch().inspect(ctx) // a fresh one, as diag's
	if err := readOnly(r.pf); err != nil {
		t.Fatal(err)
	}
	if got.Unreadable != "" || !got.Present || got.PresentUnknown || got.RulesUnreadable != "" {
		t.Fatalf("applied: %+v", got)
	}
	var texts []string
	for _, rule := range got.Rules {
		texts = append(texts, rule.Text)
		if !rule.Counted || rule.Chain != "" {
			t.Errorf("rule %+v", rule)
		}
	}
	if !slices.Equal(texts, listed) || !slices.Contains(texts, "pass out quick on utun7 all no state") {
		t.Fatalf("rules:\n%s\nwant:\n%s", strings.Join(texts, "\n"), strings.Join(listed, "\n"))
	}
	if got.Rules[1].Packets != 3000 || got.Rules[len(listed)-1].Packets != 7 || got.Rules[len(listed)-1].Text != "block return out quick all" {
		t.Errorf("counters %+v", got.Rules)
	}
	// upRules: an entry and a direct range of each family.
	wantSets := []KillSwitchSetReport{{Name: killSwitchTable, Entries: 4}, {Name: killSwitchNoDNS}}
	if !slices.Equal(got.Sets, wantSets) {
		t.Errorf("sets %+v, want %+v", got.Sets, wantSets)
	}
	want := routetable.PFReferenceReport{Recorded: true, Pid: ksRef.pid, Held: true}
	if pf := got.PF; !pf.Enabled || pf.EnabledUnreadable != "" || pf.ReferenceUnreadable != "" || pf.Reference == nil || *pf.Reference != want || ksRef.pid == 0 {
		t.Fatalf("applied: pf %+v, reference %+v, want %+v", got.PF, got.PF.Reference, want)
	}

	// pf turned off from outside: the reference recorded, no longer held.
	r.pf.disable()
	got = r.killSwitch().inspect(ctx)
	if pf := got.PF; pf.Enabled || !pf.Reference.Recorded || pf.Reference.Held || !got.Present {
		t.Fatalf("disabled: %+v, pf %+v, reference %+v", got, got.PF, got.PF.Reference)
	}

	// A listing with a line the parser can't read: unreadable, whether
	// present unknown.
	saved := r.pf.anchor(KillSwitchAnchor)
	odd := saved.clone()
	odd.rules = append(odd.rules, "pfctl: DIOCGETRULE: Device busy")
	r.pf.setAnchor(KillSwitchAnchor, odd)
	if got = r.killSwitch().inspect(ctx); !strings.Contains(got.RulesUnreadable, "not a rule") || got.Rules != nil || got.Present || !got.PresentUnknown {
		t.Fatalf("an odd listing: %+v", got)
	}
	r.pf.setAnchor(KillSwitchAnchor, saved)

	// A table pf can't list says why; the other is still read.
	r.pf.failOn(killSwitchNoDNS, errors.New("DIOCRGETADDRS: Device busy"))
	if got = r.killSwitch().inspect(ctx); len(got.Sets) != 2 || got.Sets[0] != wantSets[0] || !strings.Contains(got.Sets[1].Unreadable, "Device busy") {
		t.Fatalf("a table unreadable: %+v", got.Sets)
	}
	r.pf.failOn(killSwitchNoDNS, nil)

	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	got = r.killSwitch().inspect(ctx)
	if got.Unreadable != "" || got.Present || got.Rules != nil || got.Sets != nil || got.PF.Reference == nil || got.PF.Reference.Recorded {
		t.Fatalf("closed: %+v, reference %+v", got, got.PF.Reference)
	}
}

func TestInspectKillSwitchWithoutPfctlSaysSo(t *testing.T) {
	got := newKillSwitch(noPfctl{}, newRig(t).ksStore(), ownAddrs).inspect(context.Background())
	if !strings.Contains(got.Unreadable, "no such file") || got.Present || got.PF != nil || got.Where == "" {
		t.Fatalf("%+v", got)
	}
}

// A SIGKILLed agent leaves the guard's and the kill switch's anchors
// loaded and their pf references recorded, never closed: what root's
// diag reads without the agent (TP-133), through the same entries
// (InspectIPv6Guard's and InspectKillSwitch's, their pfctl a fake here),
// in a process that never ran either. Both anchors show with their rules
// and both references as recorded and still held, and the read changes
// nothing: pf only listed, the records as the dead agent left them, no
// directory made.
func TestADeadAgentsGuardAndKillSwitchAreReadWithoutIt(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	boot := func() (string, error) { return r.boot, nil }
	if err := r.guard().Apply(ctx, exempt(t)); err != nil {
		t.Fatal(err)
	}
	if err := r.killSwitch().Apply(ctx, upRules(t)); err != nil {
		t.Fatal(err)
	}
	refs := r.pf.references()
	records := []string{r.record(t), r.ksRecord(t)}
	if len(refs) != 2 || records[0] == "" || records[1] == "" {
		t.Fatalf("the agent left references %v, records %q", refs, records)
	}
	r.pf.forget()

	guard := inspectIPv6Guard(ctx, r.pf, r.dir, boot)
	ks := inspectKillSwitch(ctx, r.pf, r.dir, boot)
	if err := readOnly(r.pf); err != nil {
		t.Fatal(err)
	}
	if got := []string{r.record(t), r.ksRecord(t)}; !slices.Equal(got, records) {
		t.Fatalf("records %q, the agent left %q", got, records)
	}
	if guard.Unreadable != "" || !guard.Present || len(guard.Rules) != rulesFor || guard.Where != "pf anchor "+GuardAnchor ||
		guard.PF == nil || !guard.PF.Enabled || guard.PF.Reference == nil || !guard.PF.Reference.Recorded || !guard.PF.Reference.Held {
		t.Fatalf("guard %+v, pf %+v", guard, guard.PF)
	}
	if ks.Unreadable != "" || !ks.Present || len(ks.Rules) != len(r.pf.anchor(KillSwitchAnchor).rules) || ks.Where != "pf anchor "+KillSwitchAnchor ||
		ks.PF == nil || !ks.PF.Enabled || ks.PF.Reference == nil || !ks.PF.Reference.Recorded || !ks.PF.Reference.Held {
		t.Fatalf("kill switch %+v, pf %+v", ks, ks.PF)
	}
	// Each names its own reference.
	if gp, kp := guard.PF.Reference.Pid, ks.PF.Reference.Pid; gp == kp || !slices.ContainsFunc(refs, func(t pfToken) bool { return t.pid == gp }) ||
		!slices.ContainsFunc(refs, func(t pfToken) bool { return t.pid == kp }) {
		t.Fatalf("references: guard's pid %d, kill switch's %d, pf holds %v", gp, kp, refs)
	}

	// With no state directory at all, nothing is recorded, and none is made.
	missing := filepath.Join(r.dir, "not-yet")
	guard, ks = inspectIPv6Guard(ctx, r.pf, missing, boot), inspectKillSwitch(ctx, r.pf, missing, boot)
	if guard.PF.Reference == nil || guard.PF.Reference.Recorded || ks.PF.Reference == nil || ks.PF.Reference.Recorded || !guard.Present || !ks.Present {
		t.Fatalf("no records: guard %+v, kill switch %+v", guard.PF.Reference, ks.PF.Reference)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inspecting made %s: %v", missing, err)
	}
}
