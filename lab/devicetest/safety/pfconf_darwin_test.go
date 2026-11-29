package safety

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// readStock is a file of the stock listings recorded on a Mac.
func readStock(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// stockPf is fakePf as the stock Mac recorded it: its main and nat rules,
// and what `pfctl -n -v` printed for its pf.conf.
func stockPf(t *testing.T) *fakePf {
	t.Helper()
	pf := newFakePf()
	pf.rules, pf.nat = readStock(t, stockRulesFile), readStock(t, stockNatFile)
	return pf
}

// pfctl -n prints a wildcard anchor without its name, the kernel lists it
// with it: on the listings a stock Mac recorded, the pre-check puts the
// names back from pf.conf's text and lets the skip load, feeding pfctl
// the very text it read.
func TestThePfSkipPreCheckPassesOnAStockMac(t *testing.T) {
	pf := stockPf(t)
	h := pfHost(t, pf, "boot-a", "boot-a")
	if err := (&pfSkipAction{Iface: "lo"}).pre(t.Context(), h); err != nil {
		t.Fatalf("refused: %v (%v)", err, pf.calls)
	}
	if !pf.ran("-n -v -f -") {
		t.Errorf("pf.conf was never parsed: %v", pf.calls)
	}
}

// withPfConf makes text the pf.conf the core reads, and pfctl -n -v
// print parsed for it, until the test ends.
func withPfConf(t *testing.T, pf *fakePf, text, parsed string) {
	t.Helper()
	prev := readPfConf
	readPfConf = func() ([]byte, error) { return []byte(text), nil }
	t.Cleanup(func() { readPfConf = prev })
	pf.conf, pf.parsed = text, parsed
}

// What would make the undo's load of pf.conf replace someone's rules or
// skips is still refused, on the stock Mac's pf.conf: a rule it doesn't
// load, another app's anchor (pfctl prints it as nameless as Apple's),
// a rule more often than pf.conf loads it, a skip already loaded, and a
// baseline that lists no rules. A rule of a loaded anchor file's, which
// pfctl prints after the main ruleset, is never one pf.conf loads into
// the main ruleset; nor is an anchor named on a line a comment ending in
// a backslash swallows; a pf.conf with an include or a macro is refused,
// and pfctl -n failing names the command that ran.
func TestThePfSkipPreCheckRefusesWhatPfConfDoesntLoad(t *testing.T) {
	stockConf, stockParse := readStock(t, stockConfFile), readStock(t, stockParseFile)
	stockRules, stockNat := readStock(t, stockRulesFile), readStock(t, stockNatFile)
	evilRules := strings.Replace(stockRules, `anchor "com.apple/*" all`, `anchor "evil/*" all`, 1)
	for _, tc := range []struct {
		name, rules, nat string
		skip             []string
		conf, parsed     string // "": the stock ones
		want             string
	}{
		{"a rule pf.conf doesn't load", stockRules + "pass out quick all\n", stockNat, nil, "", "", `"pass out quick all" isn't one`},
		{"another app's anchor beside Apple's", stockRules + "anchor \"other.vendor/*\" all\n", stockNat, nil, "", "",
			`"anchor \"other.vendor/*\" all" isn't one`},
		{"another app's anchor instead of Apple's", "scrub-anchor \"com.apple/*\" all fragment reassemble\nanchor \"other.vendor/*\" all\n",
			stockNat, nil, "", "", `"anchor \"other.vendor/*\" all" isn't one`},
		{"another app's nat anchor", stockRules, stockNat + "nat-anchor \"other.vendor/*\" all\n", nil, "", "",
			`"nat-anchor \"other.vendor/*\" all" isn't one`},
		{"Apple's anchor twice", stockRules + "anchor \"com.apple/*\" all\n", stockNat, nil, "", "", "not as often"},
		{"a skip loaded before the run", stockRules, stockNat, []string{"lo0"}, "", "", "skips [lo0] already"},
		{"no main rules at the baseline", "", "", nil, "", "", "listed nothing at the baseline"},
		{"a loaded anchor file's rule live in the main ruleset", stockRules + "pass out quick on utun0 all\n", stockNat, nil,
			"", stockParse + "pass out quick on utun0 all\n", `"pass out quick on utun0 all" isn't one`},
		{"an anchor on a line a comment's backslash swallows", evilRules, stockNat, nil,
			strings.Replace(stockConf, "anchor \"com.apple/*\"\nload", "# Apple's \\\nanchor \"evil/*\"\nanchor \"com.apple/*\"\nload", 1), "",
			"pf.conf has a backslash (line 8)"},
		{"an include", stockRules, stockNat, nil, stockConf + "include \"/etc/pf.anchors/other\"\n", "", `line 10 ("include`},
		{"a macro", stockRules, stockNat, nil, "apple = \"com.apple\"\n" + stockConf, "", `line 1 ("apple = \"com.apple\"")`},
		{"pfctl -n refusing pf.conf", stockRules, stockNat, nil, "", "-", "pfctl -n -v -f - fed /etc/pf.conf's text: exit 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pf := stockPf(t)
			if tc.conf != "" || tc.parsed != "" {
				conf, parsed := cmp.Or(tc.conf, stockConf), cmp.Or(tc.parsed, stockParse)
				withPfConf(t, pf, conf, parsed)
				if tc.parsed == "-" {
					pf.conf = "something else"
				}
			}
			pf.rules, pf.nat, pf.skip = tc.rules, tc.nat, tc.skip
			h := pfHost(t, pf, "boot-a", "boot-a")
			err := (&pfSkipAction{Iface: "lo"}).pre(t.Context(), h)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v", err)
			}
		})
	}
}

// The load and its undo use the very bytes the pre-check checked, read
// once: pf.conf edited between the check and the load (here, another
// app's anchor added) changes neither the load nor the undo's reload, and
// the journal holds those bytes. A journal whose loaded entry holds no
// text is LEFT, nothing loaded.
func TestTheLoadAndItsUndoUseTheTextThePreCheckChecked(t *testing.T) {
	stock := readStock(t, stockConfFile)
	pf := newFakePf()
	reads := 0
	prev := readPfConf
	readPfConf = func() ([]byte, error) {
		if reads++; reads == 1 {
			return []byte(stock), nil
		}
		return []byte(stock + "anchor \"other.vendor/*\"\n"), nil
	}
	t.Cleanup(func() { readPfConf = prev })
	h := pfHost(t, pf, "boot-a", "boot-a")
	j, err := createJournal(h.runDir, "r", "boot-a")
	if err != nil {
		t.Fatal(err)
	}
	var loads []string
	h.exec = func(ctx context.Context, argv []string, stdin []byte) output {
		if strings.Join(argv[1:], " ") == "-f -" {
			loads = append(loads, string(stdin))
		}
		return pf.run(ctx, argv, stdin)
	}
	e := &engine{h: h, j: j, armed: isArmed}
	if _, err := e.do(t.Context(), skipSpec("lo")); err != nil {
		t.Fatal(err)
	}
	var journaled pfSkipAction
	if err := json.Unmarshal(j.entries()[0].Params, &journaled); err != nil || string(journaled.Conf) != stock {
		t.Errorf("journaled %q, %v", journaled.Conf, err)
	}
	res := e.restore(t.Context(), "test")
	if res.Verdict != Clean || !slices.Equal(loads, []string{"set skip on lo\n" + stock, stock}) || reads != 1 {
		t.Errorf("%+v: %d reads of pf.conf, loads %q", res, reads, loads)
	}

	pf = newFakePf()
	h = pfHost(t, pf, "boot-a", "boot-a")
	if j, err = createJournal(h.runDir, "r", "boot-a"); err != nil {
		t.Fatal(err)
	}
	a := &pfSkipAction{Iface: "lo"}
	seq, err := j.intent(a, mustJSON(a))
	if err == nil {
		loaded := pfSkipAction{Iface: "lo", Loaded: true, Rules: h.baseline.Lines["pf-rules"], Nat: h.baseline.Lines["pf-nat"], Skips: []string{"lo0"}}
		err = j.mark(seq, stateApplied, mustJSON(loaded), nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	pf.skip = []string{"lo0"}
	res = (&engine{h: h, j: j, armed: refuseChanges}).restore(t.Context(), "test")
	if res.Verdict != Left || pf.ran(reloadCall) || pf.ran("-f -") ||
		!strings.Contains(strings.Join(res.Failed, " "), "the journal holds no pf.conf text the pre-check checked") {
		t.Errorf("no text journaled: %+v (%v)", res, pf.calls)
	}
}

// stockRules takes the first printed lines, one per wildcard anchor call
// of pf.conf's, kind by kind in pfctl's order and in the text's within a
// kind, and names them from the text; lines after them (a loaded anchor
// file's) are never the main ruleset's. Comments are cut where pfctl's
// lexer cuts them. Whatever it can't line up for sure is refused.
func TestStockRulesNamesPfctlsLinesFromPfConf(t *testing.T) {
	got, err := stockRules([]byte(readStock(t, stockConfFile)), listingLines([]byte(readStock(t, stockParseFile))))
	want := []string{
		`scrub-anchor "com.apple/*" all fragment reassemble`, `nat-anchor "com.apple/*" all`, `rdr-anchor "com.apple/*" all`,
		`anchor "com.apple/*" all`, `dummynet-anchor "com.apple/*" all`,
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("the stock Mac's: %q, %v", got, err)
	}
	for _, tc := range []struct {
		name, conf, parsed string
		want               []string
		err                string
	}{
		{"two anchors of a kind, in order",
			"anchor \"a/*\"\nanchor \"b/*\"\n", "anchor \"/*\" all\nanchor \"/*\" all\n",
			[]string{`anchor "a/*" all`, `anchor "b/*" all`}, ""},
		{"kinds in pfctl's order, a loaded file's rules after them",
			"anchor \"a/*\"\nnat-anchor \"n/*\"\nload anchor \"a\" from \"/etc/pf.anchors/a\"\n",
			"nat-anchor \"/*\" all\nanchor \"/*\" all\nanchor \"/*\" all\npass out quick on utun0 all\n",
			[]string{`nat-anchor "n/*" all`, `anchor "a/*" all`}, ""},
		{"comments",
			"# anchor \"x/*\"\nanchor \"a/*\" # Apple's \"hook\n\t \n", "anchor \"/*\" all\n", []string{`anchor "a/*" all`}, ""},
		{"a comment ending in a backslash, swallowing an anchor pfctl never loads",
			"anchor \"a/*\"\n# Apple's \\\nanchor \"evil/*\"\n", "anchor \"/*\" all\nanchor \"/*\" all\n", nil, "backslash (line 2)"},
		{"a continued line", "anchor \\\n\"a/*\"\n", "anchor \"/*\" all\n", nil, "backslash (line 1)"},
		{"an include", "anchor \"a/*\"\ninclude \"/etc/pf.other\"\n", "anchor \"/*\" all\nanchor \"/*\" all\n", nil, `line 2 ("include`},
		{"a macro", "a = \"x\"\nanchor \"a/*\"\n", "anchor \"/*\" all\n", nil, `line 1 ("a = \"x\"")`},
		{"an anchor with options", "anchor \"a/*\" in on lo0\n", "anchor \"/*\" in on lo0 all\n", nil, `line 1 ("anchor \"a/*\" in on lo0")`},
		{"a binat anchor", "binat-anchor \"a/*\"\n", "binat-anchor \"/*\" all\n", nil, `line 1 ("binat-anchor`},
		{"a rule", "anchor \"a/*\"\npass all\n", "anchor \"/*\" all\npass all\n", nil, `line 2 ("pass all")`},
		{"an inline anchor", "anchor \"a/*\"\nanchor \"x\" {\npass all\n}\n", "anchor \"/*\" all\nanchor \"x\" all {\npass all\n}\n",
			nil, `line 2 ("anchor \"x\" {")`},
		{"a # inside quotes", "anchor \"a/*\" \"#\"\n", "anchor \"/*\" all\n", nil, `line 1 ("anchor \"a/*\" \"#\"")`},
		{"a quote left open", "anchor \"a/*\" \"#\nanchor \"b/*\"\n", "anchor \"/*\" all\n", nil, "line 1 leaves a quote open"},
		{"a carriage return", "anchor \"a/*\"\r\n", "anchor \"/*\" all\n", nil, "line 1"},
		{"a wildcard rule pfctl printed no line for", "anchor \"a/*\"\nanchor \"b/*\"\n", "anchor \"/*\" all\n", nil, "printed 1 rules for pf.conf's 2"},
		{"a printed line of another kind where a call comes",
			"anchor \"a/*\"\nnat-anchor \"n/*\"\n", "anchor \"/*\" all\nnat-anchor \"/*\" all\n", nil, `printed "anchor \"/*\" all" where pf.conf's nat-anchor "n/*" comes`},
		{"a named line where a call comes", "anchor \"a/*\"\n", "anchor \"a/*\" all\n", nil, `where pf.conf's anchor "a/*" comes`},
	} {
		got, err := stockRules([]byte(tc.conf), listingLines([]byte(tc.parsed)))
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: %q, %v", tc.name, got, err)
			}
			continue
		}
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, %v", tc.name, got, err)
		}
	}
}
