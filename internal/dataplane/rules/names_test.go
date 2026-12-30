package rules

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func TestNamesFollowTheRulesFirstMatchWins(t *testing.T) {
	exit2, exit1 := netmap.ToChain("exit2"), netmap.ToChain("exit1")
	usable := func(name string) bool { return name != "gone" }
	tests := []struct {
		name  string
		rules []string
		want  map[string]netmap.Action
	}{
		{"no rules: everything direct", nil, map[string]netmap.Action{"example.com": netmap.Direct}},
		{"rules without default: the rest blocked", []string{"domain:a.example -> chain:exit2"}, map[string]netmap.Action{
			"a.example": exit2, "b.example": netmap.Block,
		}},
		{"domain is exact, domain-suffix covers the name and below", []string{
			"domain:shop.example.org -> chain:exit1",
			"domain-suffix:example.org -> direct",
			"default -> chain:exit2",
		}, map[string]netmap.Action{
			"shop.example.org":     exit1,
			"www.shop.example.org": netmap.Direct,
			"example.org":          netmap.Direct,
			"a.b.example.org":      netmap.Direct,
			"notexample.org":       exit2,
			"org":                  exit2,
			"example.com":          exit2,
		}},
		{"an earlier suffix beats a later exact name", []string{
			"domain-suffix:example.org -> chain:exit2",
			"domain:www.example.org -> direct",
			"default -> block",
		}, map[string]netmap.Action{"www.example.org": exit2}},
		{"a more specific suffix later loses", []string{
			"domain-suffix:org -> direct",
			"domain-suffix:example.org -> chain:exit2",
			"default -> chain:exit2",
		}, map[string]netmap.Action{"m.example.org": netmap.Direct}},
		{"address rules can't decide a name", []string{
			"local -> direct",
			"geoip:dm -> direct",
			"cidr:192.0.2.0/24 -> block",
			"default -> chain:exit2",
		}, map[string]netmap.Action{"example.org": exit2, "lan": exit2}},
		{"geosite turns later direct rules off", []string{
			"geosite:video -> chain:exit2",
			"domain-suffix:org -> direct",
			"default -> chain:exit2",
		}, map[string]netmap.Action{"example.org": exit2}},
		{"a direct geosite doesn't", []string{
			"geosite:dm -> direct",
			"domain-suffix:org -> direct",
			"default -> chain:exit2",
		}, map[string]netmap.Action{"example.org": netmap.Direct}},
		{"a chain that can't carry traffic blocks, never falls through", []string{
			"domain-suffix:example.com -> chain:gone",
			"default -> direct",
		}, map[string]netmap.Action{"www.example.com": netmap.Block, "example.org": netmap.Direct}},
		{"the first default wins", []string{
			"default -> chain:exit2",
			"default -> direct",
			"domain:late.example -> direct",
		}, map[string]netmap.Action{"late.example": exit2, "x.example": exit2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var entries []Entry
			for i, text := range tt.rules {
				r, err := netmap.ParseRule(text)
				if err != nil {
					t.Fatal(err)
				}
				entries = append(entries, Entry{Rule: r, Origin: OriginSpace, Index: i})
			}
			n := CompileNames(entries, Options{Chain: usable})
			for name, want := range tt.want {
				if got, _ := n.Lookup(name); got != want {
					t.Errorf("Lookup(%q) = %v, want %v", name, got, want)
				}
			}
		})
	}
}

func TestNamesBlockUnknownActionsAndKeepUnknownMatchersFailClosed(t *testing.T) {
	entries := []Entry{
		{Rule: netmap.Rule{Match: netmap.Match{Kind: netmap.MatchDomain, Value: "a.example"}, Action: netmap.Action{Kind: 9}}},
		{Rule: netmap.Rule{Match: netmap.Match{Kind: 42, Value: "x"}, Action: netmap.ToChain("exit2")}},
		{Rule: netmap.Rule{Match: netmap.Match{Kind: netmap.MatchDomain, Value: "b.example"}, Action: netmap.Direct}},
		{Rule: netmap.Rule{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.ToChain("exit2")}},
	}
	n := CompileNames(entries, Options{})
	if got, _ := n.Lookup("a.example"); got != netmap.Block {
		t.Errorf("unknown action: %v, want block", got)
	}
	if got, _ := n.Lookup("b.example"); got != netmap.ToChain("exit2") {
		t.Errorf("direct after an unknown matcher: %v, want the default's chain", got)
	}
}

// The effective list a device gets, presets included, decides names the
// same way: "off" sends every name through the chain.
func TestNamesFollowPresets(t *testing.T) {
	space := []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.Direct}}
	own, err := netmap.ParseRule("domain-suffix:example.org -> direct")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := Effective(space, netmap.RulePresets{Chain: "exit2"}, Local{SplitTunnel: SplitTunnelOff, Rules: []netmap.Rule{own}})
	if err != nil {
		t.Fatal(err)
	}
	n := CompileNames(entries, Options{})
	if got, _ := n.Lookup("www.example.org"); got != netmap.Direct {
		t.Errorf("own rule: %v", got)
	}
	if got, _ := n.Lookup("example.com"); got != netmap.ToChain("exit2") {
		t.Errorf("preset: %v", got)
	}
}

// The first rule that matches a site's name or its address decides, whichever it is by.
func TestTheWayToASite(t *testing.T) {
	exit2, exit1 := netmap.ToChain("exit2"), netmap.ToChain("exit1")
	xx := netip.MustParseAddr("192.0.2.1")      // on the list xx
	other := netip.MustParseAddr("203.0.113.1") // on none
	overlay := netip.MustParseAddr("100.64.0.9")
	for _, tt := range []struct {
		what  string
		rules []string
		name  string
		at    netip.Addr
		want  netmap.Action
	}{
		{"a name ahead", []string{"domain-suffix:a.example -> direct", "default -> chain:exit2"}, "www.a.example", other, netmap.Direct},
		{"another site there", []string{"domain-suffix:a.example -> direct", "default -> chain:exit2"}, "b.example", other, exit2},
		{"a chain's name, whose address is direct", []string{"domain-suffix:a.example -> chain:exit1", "geoip:xx -> direct", "default -> chain:exit2"}, "a.example", xx, exit1},
		{"the address first", []string{"geoip:xx -> chain:exit1", "domain-suffix:a.example -> direct", "default -> chain:exit2"}, "a.example", xx, exit1},
		{"the address first, but of another list", []string{"geoip:xx -> chain:exit1", "domain-suffix:a.example -> direct", "default -> chain:exit2"}, "a.example", other, netmap.Direct},
		{"a direct address first", []string{"geoip:xx -> direct", "domain:a.example -> chain:exit1", "default -> chain:exit2"}, "a.example", xx, netmap.Direct},
		{"the default first", []string{"default -> chain:exit2", "domain:a.example -> direct"}, "a.example", other, exit2},
		{"a list that hasn't come", []string{"geoip:late -> chain:exit1", "domain:a.example -> direct", "default -> chain:exit2"}, "a.example", other, exit2},
		{"a direct one that hasn't come", []string{"geoip:late -> direct", "domain:a.example -> direct", "default -> chain:exit2"}, "a.example", other, netmap.Direct},
		{"a list that hasn't come, and a chain's name", []string{"geoip:late -> chain:exit2", "domain:a.example -> chain:exit1", "default -> direct"}, "a.example", other, exit1},
		{"a chain that carries nothing", []string{"domain:a.example -> chain:gone", "default -> direct"}, "a.example", other, netmap.Block},
		{"no rule", []string{"domain:a.example -> direct"}, "b.example", other, netmap.Block},
		{"the overlay is the peers'", []string{"domain:a.example -> direct", "default -> chain:exit2"}, "a.example", overlay, netmap.Block},
	} {
		var entries []Entry
		for i, text := range tt.rules {
			r, err := netmap.ParseRule(text)
			if err != nil {
				t.Fatal(err)
			}
			entries = append(entries, Entry{Rule: r, Origin: OriginSpace, Index: i})
		}
		o := Options{Overlay: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10")}, Chain: func(name string) bool { return name != "gone" },
			GeoIP: func(name string) (*lists.Set, bool) {
				return setOf([]netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}), name == "xx"
			}}
		if got := Compile(entries, o).Way(CompileNames(entries, o), tt.name, tt.at); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.what, got, tt.want)
		}
	}
}

// Where a rule by name decides connections as well, only what it still can't do is told.
func TestCompileForSites(t *testing.T) {
	entries := entriesOf(mustRules(t, "domain:a.example -> chain:exit1\ndomain:b.example -> chain:gone\ndomain:c.example -> direct\ngeosite:x -> block\ndomain:d.example -> direct\ncidr:192.0.2.0/24 -> direct\ndefault -> chain:exit2"), OriginSpace)
	o := Options{Sites: true, Chain: onlyChains("exit2", "exit1")}
	table, names := Compile(entries, o), CompileNames(entries, o)
	want := []Skip{{OriginSpace, 1, ReasonNoChain}, {OriginSpace, 3, ReasonByNameUndercut}, {OriginSpace, 4, ReasonAfterUnknown}}
	if got := table.Skipped(); !slices.Equal(got, want) {
		t.Errorf("skipped %v, want %v", got, want)
	}
	if got := table.Chains(); !slices.Equal(got, []string{"exit1", "exit2"}) {
		t.Errorf("chains %v", got)
	}
	for name, want := range map[string]netmap.Action{"a.example": exit1, "b.example": netmap.Block, "c.example": netmap.Direct, "d.example": netmap.Direct} {
		if got := table.Way(names, name, netip.MustParseAddr("192.0.2.1")); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	if got := table.Way(names, "d.example", netip.MustParseAddr("198.51.100.1")); got != exit2 {
		t.Errorf("after a list of sites that isn't known, direct: %v", got)
	}
}
