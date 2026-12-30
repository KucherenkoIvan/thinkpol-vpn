package netmap

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	netmapv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/netmap/v1"
)

// Rule says where traffic to some destinations goes. Rules are in order, and the first that
// matches a destination decides.
type Rule struct {
	Match  Match
	Action Action
}

// MatchKind is what a rule looks at. A section may have a kind from a newer version, unknown
// here.
type MatchKind uint8

const (
	MatchDefault      MatchKind = iota + 1 // every destination
	MatchLocal                             // the ranges of a local network, multicast included
	MatchCIDR                              // a prefix
	MatchGeoIP                             // a GeoIP list, by the name of the section's geoip blob
	MatchDomain                            // a domain name, exactly
	MatchDomainSuffix                      // a domain and every name under it
	MatchGeoSite                           // a geosite list, by the name of the section's geosite blob
)

var matchNames = [...]string{
	MatchDefault: "default", MatchLocal: "local", MatchCIDR: "cidr", MatchGeoIP: "geoip",
	MatchDomain: "domain", MatchDomainSuffix: "domain-suffix", MatchGeoSite: "geosite",
}

func (k MatchKind) known() bool { return k >= MatchDefault && k <= MatchGeoSite }

// String is the kind as [ParseMatch] reads it, such as "cidr".
func (k MatchKind) String() string {
	if k.known() {
		return matchNames[k]
	}
	return "MatchKind(" + strconv.Itoa(int(k)) + ")"
}

// ByName reports whether the kind looks at a destination's name, which an IP packet doesn't
// show, rather than at its address.
func (k MatchKind) ByName() bool {
	return k == MatchDomain || k == MatchDomainSuffix || k == MatchGeoSite
}

// Match is which destinations a rule is for.
type Match struct {
	Kind   MatchKind
	Prefix netip.Prefix // for MatchCIDR alone
	// Value is the list's name or the domain, and empty for a kind that needs none. For an
	// unknown kind it is what the map has.
	Value string
}

// String is the match as [ParseMatch] reads it.
func (m Match) String() string {
	switch m.Kind {
	case MatchDefault, MatchLocal:
		return m.Kind.String()
	case MatchCIDR:
		return "cidr:" + prefixString(m.Prefix)
	}
	return m.Kind.String() + ":" + m.Value
}

// ActionKind is what a rule does.
type ActionKind uint8

const (
	ActionDirect ActionKind = iota + 1 // around the space, by the ordinary internet
	ActionChain                        // through a chain of the space
	ActionBlock                        // nowhere: it is refused
)

func (k ActionKind) known() bool { return k >= ActionDirect && k <= ActionBlock }

// String is "direct", "chain" or "block".
func (k ActionKind) String() string {
	switch k {
	case ActionDirect:
		return "direct"
	case ActionChain:
		return "chain"
	case ActionBlock:
		return "block"
	}
	return "ActionKind(" + strconv.Itoa(int(k)) + ")"
}

// Action is what happens to the traffic. Compare actions with ==.
type Action struct {
	Kind  ActionKind
	Chain string // a [Chain]'s name, for ActionChain alone
}

// The actions that need no name.
var (
	Direct = Action{Kind: ActionDirect}
	Block  = Action{Kind: ActionBlock}
)

// ToChain is the action that sends traffic through the chain called name.
func ToChain(name string) Action { return Action{Kind: ActionChain, Chain: name} }

// String is the action as [ParseRule] reads it.
func (a Action) String() string {
	if a.Kind == ActionChain {
		return "chain:" + a.Chain
	}
	return a.Kind.String()
}

// String is the rule as [ParseRule] reads it.
func (r Rule) String() string { return r.Match.String() + " -> " + r.Action.String() }

// Chain is a way out to the internet, by its name. Its exit node is one of the section's peers,
// and the ways there are that [Peer]'s Paths.
type Chain struct {
	Name     string
	ExitNode NodeID
}

// RulePresets are what the node needs for a split tunnel that its user picks in place of the
// section's rules: [SplitTunnelOff] sends all but local traffic through Chain, and
// [SplitTunnelDomesticDirect] also lets the addresses of the list Domestic go direct. Without the
// field that it needs, a split tunnel can't be picked.
type RulePresets struct {
	Domestic string // the name of a list of kind [BlobGeoIP], such as a country's
	Chain    string
	// Exits are the names of the chains that the user may pick, the usual one first.
	Exits []string
}

const (
	maxListName  = 32
	maxChainName = maxListName
	maxDomain    = 253
)

// IPv4 is matched only as IPv4 (lists hold the same rule), so no IPv6 cidr may
// lie inside ::ffff:0:0/96, and one around it (::/0) matches all of IPv6 but it.
var mappedRange = netip.MustParsePrefix("::ffff:0:0/96")

// ParseRule reads a rule as "<match> -> <action>", such as "geoip:nl -> direct". The match is what
// [ParseMatch] reads, and the action is "direct", "block" or "chain:<name>". For -> the arrow →
// does too.
func ParseRule(s string) (Rule, error) {
	m, a, ok := strings.Cut(s, "->")
	if !ok {
		m, a, ok = strings.Cut(s, "→")
	}
	if !ok {
		return Rule{}, fmt.Errorf("rule %q: want <match> -> <action>", s)
	}
	match, err := ParseMatch(strings.TrimSpace(m))
	if err != nil {
		return Rule{}, err
	}
	action, err := parseAction(strings.TrimSpace(a))
	if err != nil {
		return Rule{}, err
	}
	return Rule{Match: match, Action: action}, nil
}

// ParseMatch reads which destinations a rule is for: "default", "local", "cidr:192.0.2.0/24",
// "geoip:<list>", "domain:<name>", "domain-suffix:<name>" or "geosite:<list>". A domain gets
// lowercase and loses a dot at its end; one with other letters must be in its xn-- form. A prefix
// with bits set past its length is an error.
func ParseMatch(s string) (Match, error) {
	kind, arg, hasArg := strings.Cut(s, ":")
	var m Match
	for k := MatchDefault; k <= MatchGeoSite; k++ {
		if matchNames[k] == kind {
			m.Kind = k
		}
	}
	switch m.Kind {
	case 0:
		return Match{}, fmt.Errorf("matcher %q: unknown kind %q", s, kind)
	case MatchDefault, MatchLocal:
		if hasArg {
			return Match{}, fmt.Errorf("matcher %q: %s takes no argument", s, kind)
		}
	case MatchCIDR:
		p, err := netip.ParsePrefix(arg)
		if err != nil {
			return Match{}, fmt.Errorf("matcher %q: %v", s, err)
		}
		m.Prefix = p
	case MatchDomain, MatchDomainSuffix:
		m.Value = strings.TrimSuffix(strings.ToLower(arg), ".")
	default:
		m.Value = arg
	}
	if err := m.check(); err != nil {
		return Match{}, fmt.Errorf("matcher %q: %w", s, err)
	}
	return m, nil
}

func parseAction(s string) (Action, error) {
	var a Action
	switch kind, name, _ := strings.Cut(s, ":"); {
	case s == "direct":
		a = Direct
	case s == "block":
		a = Block
	case kind == "chain":
		a = ToChain(name)
	default:
		return Action{}, fmt.Errorf("action %q: want direct, block or chain:<name>", s)
	}
	if err := a.check(); err != nil {
		return Action{}, fmt.Errorf("action %q: %w", s, err)
	}
	return a, nil
}

// check is the builder's rule. Readers don't apply it: a node keeps a rule it
// can't enforce and reports it.
func (r Rule) check() error {
	if err := r.Match.check(); err != nil {
		return fmt.Errorf("rule %s: %w", r, err)
	}
	if err := r.Action.check(); err != nil {
		return fmt.Errorf("rule %s: %w", r, err)
	}
	return nil
}

func (m Match) check() error {
	if !m.Kind.known() {
		return fmt.Errorf("unknown matcher kind %d", m.Kind)
	}
	if m.Kind != MatchCIDR && m.Prefix.IsValid() {
		return errors.New("a prefix on a matcher other than cidr")
	}
	switch m.Kind {
	case MatchDefault, MatchLocal:
		if m.Value != "" {
			return fmt.Errorf("%s takes no argument", m.Kind)
		}
	case MatchCIDR:
		p := m.Prefix
		switch {
		case m.Value != "":
			return errors.New("cidr has a prefix, not a value")
		case !p.IsValid() || p.Addr().Zone() != "":
			return fmt.Errorf("prefix %v", p)
		case p != p.Masked():
			return fmt.Errorf("prefix %v has host bits set", p)
		case p.Addr().Is6() && p.Overlaps(mappedRange) && p.Bits() >= mappedRange.Bits():
			return fmt.Errorf("prefix %v is inside %v: match IPv4 as IPv4", p, mappedRange)
		}
	case MatchGeoIP, MatchGeoSite:
		return CheckListName(m.Value)
	case MatchDomain, MatchDomainSuffix:
		return checkDomain(m.Value)
	}
	return nil
}

func (a Action) check() error {
	switch {
	case !a.Kind.known():
		return fmt.Errorf("unknown action kind %d", a.Kind)
	case a.Kind == ActionChain:
		return CheckChainName(a.Chain)
	case a.Chain != "":
		return fmt.Errorf("%s names a chain", a.Kind)
	}
	return nil
}

// CheckListName returns an error if name can't be a list's: 1 to 32 lowercase letters, digits and
// dashes, beginning with a letter or digit.
func CheckListName(name string) error {
	if checkName(name, maxListName, true) {
		return nil
	}
	return fmt.Errorf("list name %q: use 1-%d lowercase letters, digits and dashes, starting with a letter or digit", name, maxListName)
}

// CheckChainName returns an error if name can't be a chain's. The rule is [CheckListName]'s.
func CheckChainName(name string) error {
	if checkName(name, maxChainName, true) {
		return nil
	}
	return fmt.Errorf("chain name %q: use 1-%d lowercase letters, digits and dashes, starting with a letter or digit", name, maxChainName)
}

// checkDomain takes IDNs in their xn-- form.
func checkDomain(d string) error {
	if d == "" || len(d) > maxDomain {
		return fmt.Errorf("domain %q", d)
	}
	for label := range strings.SplitSeq(d, ".") {
		if label == "" || len(label) > maxLabel || label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("domain %q", d)
		}
		for _, c := range label {
			if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
				continue
			}
			return fmt.Errorf("domain %q", d)
		}
	}
	return nil
}

// rulesWellFormed is the readers' check: an unknown kind passes, and the rule
// is reported as not enforced.
func (s *Section) rulesWellFormed() error {
	for i, r := range s.Rules {
		if r.Match.Kind == 0 || r.Action.Kind == 0 {
			return fmt.Errorf("rule %d: matcher or action unspecified", i)
		}
	}
	chains := make(map[string]bool, len(s.Chains))
	for _, c := range s.Chains {
		if c.Name == "" || chains[c.Name] {
			return fmt.Errorf("chain %q unnamed or listed twice", c.Name)
		}
		chains[c.Name] = true
		if c.ExitNode.IsZero() || c.ExitNode == s.Node.ID {
			return fmt.Errorf("chain %q: exit node is zero or the node itself", c.Name)
		}
	}
	return nil
}

// validateRules is Build's check. No two chains may end at the same exit node:
// WireGuard holds one session per exit node and the path layer uses one path to it
// at a time, so two such chains could never carry traffic at once.
func (s *Section) validateRules() error {
	if !s.Node.Tunnel && (len(s.Rules) > 0 || len(s.Chains) > 0 || s.Presets.set()) {
		return errors.New("rules, chains and presets are for nodes with tunnel on")
	}
	named := make(map[BlobKind]map[string]bool)
	for _, b := range s.Blobs {
		if b.Name == "" {
			continue
		}
		if named[b.Kind] == nil {
			named[b.Kind] = make(map[string]bool)
		}
		if named[b.Kind][b.Name] {
			return fmt.Errorf("two %v blobs named %q", b.Kind, b.Name)
		}
		named[b.Kind][b.Name] = true
	}
	peers := make(map[NodeID]bool, len(s.Peers))
	for _, p := range s.Peers {
		peers[p.ID] = true
	}
	chains := make(map[string]bool, len(s.Chains))
	exits := make(map[NodeID]string, len(s.Chains))
	for _, c := range s.Chains {
		if err := CheckChainName(c.Name); err != nil {
			return err
		}
		if !peers[c.ExitNode] {
			return fmt.Errorf("chain %s: exit node %v is not a peer", c.Name, c.ExitNode)
		}
		if other, ok := exits[c.ExitNode]; ok {
			return fmt.Errorf("chains %s and %s end at the same exit node", other, c.Name)
		}
		exits[c.ExitNode] = c.Name
		chains[c.Name] = true
	}
	for _, r := range s.Rules {
		if err := r.check(); err != nil {
			return err
		}
		switch {
		case r.Action.Kind == ActionChain && !chains[r.Action.Chain]:
			return fmt.Errorf("rule %s: no chain %s", r, r.Action.Chain)
		case r.Match.NamesAList() && !named[listBlobKind(r.Match.Kind)][r.Match.Value]:
			return fmt.Errorf("rule %s: no %v blob named %s", r, listBlobKind(r.Match.Kind), r.Match.Value)
		}
	}
	if !EndsWithDefault(s.Rules) {
		return errors.New("rules: the last rule must match default, so every destination has an action")
	}
	if d := s.Presets.Domestic; d != "" && !named[BlobGeoIP][d] {
		return fmt.Errorf("presets: no geoip blob named %q", d)
	}
	if c := s.Presets.Chain; c != "" && !chains[c] {
		return fmt.Errorf("presets: no chain %q", c)
	}
	for i, c := range s.Presets.Exits {
		switch {
		case !chains[c]:
			return fmt.Errorf("presets: no chain %q to offer as an exit", c)
		case slices.Contains(s.Presets.Exits[:i], c):
			return fmt.Errorf("presets: exit %q is offered twice", c)
		}
	}
	return nil
}

func listBlobKind(k MatchKind) BlobKind {
	if k == MatchGeoSite {
		return BlobGeoSite
	}
	return BlobGeoIP
}

// NamesAList reports whether Value is the name of a list.
func (m Match) NamesAList() bool { return m.Kind == MatchGeoIP || m.Kind == MatchGeoSite }

// EndsWithDefault reports whether every destination has a rule: the last one matches all. No
// rules at all are fine too: then nothing goes through the space.
func EndsWithDefault(rules []Rule) bool {
	return len(rules) == 0 || rules[len(rules)-1].Match.Kind == MatchDefault
}

func (p RulePresets) set() bool { return p.Domestic != "" || p.Chain != "" || len(p.Exits) > 0 }

// chainsEndAtExits skips a node outside the map (a shared node): the builder of
// the map that has it checks it.
func chainsEndAtExits(recipients []Recipient) error {
	nodes := make(map[NodeID]*NodeSettings, len(recipients))
	for i := range recipients {
		n := &recipients[i].Section.Node
		nodes[n.ID] = n
	}
	for i, r := range recipients {
		for _, c := range r.Section.Chains {
			if exit, ok := nodes[c.ExitNode]; ok && !exit.Egress {
				return fmt.Errorf("recipient %d: chain %s ends at %v, which has egress off", i, c.Name, c.ExitNode)
			}
		}
	}
	return nil
}

func rulesToProto(s *Section, pb *netmapv1.Section) {
	for _, r := range s.Rules {
		value := r.Match.Value
		if r.Match.Kind == MatchCIDR {
			value = prefixString(r.Match.Prefix)
		}
		pb.RoutingRules = append(pb.RoutingRules, &netmapv1.Rule{
			Match: netmapv1.MatchKind(r.Match.Kind), Value: value,
			Action: netmapv1.ActionKind(r.Action.Kind), Chain: r.Action.Chain,
		})
	}
	for _, c := range s.Chains {
		pb.Chains = append(pb.Chains, &netmapv1.Chain{Name: c.Name, ExitNode: idBytes(c.ExitNode)})
	}
	if p := s.Presets; p.set() {
		pb.RulePresets = &netmapv1.RulePresets{Domestic: p.Domestic, Chain: p.Chain, Exits: p.Exits}
	}
}

// rulesFromProto keeps unknown matcher and action kinds: the node reports such
// rules as not enforced.
func rulesFromProto(pb *netmapv1.Section, s *Section) error {
	for i, pr := range pb.GetRoutingRules() {
		r := Rule{
			Match:  Match{Kind: MatchKind(min(uint32(pr.GetMatch()), 255)), Value: pr.GetValue()},
			Action: Action{Kind: ActionKind(min(uint32(pr.GetAction()), 255)), Chain: pr.GetChain()},
		}
		if r.Match.Kind == MatchCIDR {
			p, err := parsePrefix(r.Match.Value)
			if err != nil {
				return fmt.Errorf("rule %d: %w", i, err)
			}
			r.Match.Prefix, r.Match.Value = p, ""
		}
		s.Rules = append(s.Rules, r)
	}
	for _, pc := range pb.GetChains() {
		exit, err := toArray[NodeID]("chain exit node", pc.GetExitNode())
		if err != nil {
			return err
		}
		s.Chains = append(s.Chains, Chain{Name: pc.GetName(), ExitNode: exit})
	}
	if p := pb.GetRulePresets(); p != nil {
		s.Presets = RulePresets{Domestic: p.GetDomestic(), Chain: p.GetChain(), Exits: p.GetExits()}
	}
	return nil
}
