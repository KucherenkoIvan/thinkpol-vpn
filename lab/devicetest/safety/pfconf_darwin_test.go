package safety

import (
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

// What would make the undo's load of pf.conf replace someone's rules or
// skips is still refused, on the stock Mac's pf.conf: a rule it doesn't
// load, another app's anchor (pfctl prints it as nameless as Apple's),
// a rule more often than pf.conf loads it, a skip already loaded, and a
// baseline that lists no rules.
func TestThePfSkipPreCheckRefusesWhatPfConfDoesntLoad(t *testing.T) {
	stockRules, stockNat := readStock(t, stockRulesFile), readStock(t, stockNatFile)
	for _, tc := range []struct {
		name, rules, nat string
		skip             []string
		want             string
	}{
		{"a rule pf.conf doesn't load", stockRules + "pass out quick all\n", stockNat, nil, `"pass out quick all" isn't one`},
		{"another app's anchor beside Apple's", stockRules + "anchor \"other.vendor/*\" all\n", stockNat, nil,
			`"anchor \"other.vendor/*\" all" isn't one`},
		{"another app's anchor instead of Apple's", "scrub-anchor \"com.apple/*\" all fragment reassemble\nanchor \"other.vendor/*\" all\n",
			stockNat, nil, `"anchor \"other.vendor/*\" all" isn't one`},
		{"another app's nat anchor", stockRules, stockNat + "nat-anchor \"other.vendor/*\" all\n", nil,
			`"nat-anchor \"other.vendor/*\" all" isn't one`},
		{"Apple's anchor twice", stockRules + "anchor \"com.apple/*\" all\n", stockNat, nil, "not as often"},
		{"a skip loaded before the run", stockRules, stockNat, []string{"lo0"}, "skips [lo0] already"},
		{"no main rules at the baseline", "", "", nil, "listed nothing at the baseline"},
	} {
		pf := stockPf(t)
		pf.rules, pf.nat, pf.skip = tc.rules, tc.nat, tc.skip
		h := pfHost(t, pf, "boot-a", "boot-a")
		err := (&pfSkipAction{Iface: "lo"}).pre(t.Context(), h)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// stockRules lines pfctl's nameless lines up with pf.conf's wildcard
// rules kind by kind, in order; the nameless lines left over (a loaded
// anchor's rules) are dropped; a commented-out rule or a continued line
// names nothing; what can't be lined up is refused.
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
			"anchor \"a/*\"\nanchor \"b/*\" in on lo0\n", "anchor \"/*\" all\nanchor \"/*\" in on lo0 all\n",
			[]string{`anchor "a/*" all`, `anchor "b/*" in on lo0 all`}, ""},
		{"a commented-out rule",
			"# anchor \"x/*\"\nanchor \"a/*\" # Apple's\n", "anchor \"/*\" all\n", []string{`anchor "a/*" all`}, ""},
		{"a continued line",
			"anchor \"a/*\"\npass in on \\\nanchor \"x/*\"\n", "anchor \"/*\" all\nanchor \"/*\" all\n", []string{`anchor "a/*" all`}, ""},
		{"a wildcard rule pfctl printed no line for", "anchor \"a/*\"\nanchor \"b/*\"\n", "anchor \"/*\" all\n", nil, `anchor "b/*" printed no rule`},
		{"an inline anchor", "anchor \"a/*\"\nanchor \"x\" {\npass all\n}\n", "anchor \"/*\" all\nanchor \"x\" all {\npass all\n}\n",
			nil, "inline anchor"},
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
