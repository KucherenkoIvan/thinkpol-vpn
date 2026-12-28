package rules

import (
	"math"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Names is a rule list compiled for DNS names (docs/design/routing.md "DNS is
// routing"). A name's action decides which upstream answers it; a connection to
// the site goes by [Table.Way] on a phone, and elsewhere by the address rules alone.
//
// It fails closed as Compile does, seen from names:
//
//   - address matchers (local, cidr, geoip) can't decide a name and are
//     passed over;
//   - a matcher whose names aren't known (geosite, which has no list format
//     yet; an unknown matcher) matches nothing and, unless it is direct
//     itself, turns off every later direct rule.
type Names struct {
	exact, suffix map[string]nameRule
	rest          nameRule
}

type nameRule struct {
	index  int // in the effective list: the first match wins
	action netmap.Action
}

// CompileNames uses only Chain of the options.
func CompileNames(entries []Entry, o Options) *Names {
	n := &Names{exact: map[string]nameRule{}, suffix: map[string]nameRule{}, rest: nameRule{index: math.MaxInt, action: netmap.Block}}
	if len(entries) == 0 {
		n.rest.action = netmap.Direct
		return n
	}
	unknown := false
	for i, e := range entries {
		r := e.Rule
		switch r.Match.Kind {
		case netmap.MatchDomain, netmap.MatchDomainSuffix, netmap.MatchDefault:
		case netmap.MatchLocal, netmap.MatchCIDR, netmap.MatchGeoIP:
			continue
		default:
			unknown = unknown || r.Action.Kind != netmap.ActionDirect
			continue
		}
		action := r.Action
		switch {
		case action != netmap.Direct && action != netmap.Block && (action.Kind != netmap.ActionChain || action.Chain == ""):
			action = netmap.Block
		case action.Kind == netmap.ActionChain && o.Chain != nil && !o.Chain(action.Chain):
			action = netmap.Block
		case action == netmap.Direct && unknown:
			continue
		}
		rule := nameRule{index: i, action: action}
		switch r.Match.Kind {
		case netmap.MatchDefault:
			if n.rest.index == math.MaxInt {
				n.rest = rule
			}
		case netmap.MatchDomain:
			if _, ok := n.exact[r.Match.Value]; !ok {
				n.exact[r.Match.Value] = rule
			}
		case netmap.MatchDomainSuffix:
			if _, ok := n.suffix[r.Match.Value]; !ok {
				n.suffix[r.Match.Value] = rule
			}
		}
	}
	return n
}

// Lookup takes the name lowercase and without the trailing dot. byName is false where
// only the default rule matches.
func (n *Names) Lookup(name string) (action netmap.Action, byName bool) {
	r := n.first(name)
	return r.action, r.index != n.rest.index
}

// Any is whether some rule is by name.
func (n *Names) Any() bool { return len(n.exact)+len(n.suffix) > 0 }

func (n *Names) first(name string) nameRule {
	best := n.rest
	if r, ok := n.exact[name]; ok && r.index < best.index {
		best = r
	}
	for d := name; ; {
		if r, ok := n.suffix[d]; ok && r.index < best.index {
			best = r
		}
		i := strings.IndexByte(d, '.')
		if i < 0 {
			break
		}
		d = d[i+1:]
	}
	return best
}
