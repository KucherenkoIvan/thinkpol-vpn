package devmap

import (
	_ "embed"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// Reference is the spec format, annotated: a spec using every field.
//
//go:embed reference.yaml
var Reference string

// Spec is a validated spec (see the package doc for the format).
type Spec struct {
	File string
	// Lab marks the only kind InsecureSeededSecrets takes. Nothing of it goes
	// into the map.
	Lab bool
	// IPv4Network is 100.64.0.0/10 unless the spec narrows it. IPv6Network is
	// invalid when the spec leaves it to the space's keys.
	IPv4Network netip.Prefix
	IPv6Network netip.Prefix
	// SpaceName makes the zones of the overlay names devices resolve
	// (netmap.Zones); empty: no names in the map.
	SpaceName string
	Nodes     []Node
	Paths     []Path
	// Rules and Presets go into every device's section, each with the chains
	// it needs (chainsOf).
	Rules   []netmap.Rule
	Chains  []Chain
	Presets netmap.RulePresets
	// Lists all go into the map's header, and into the sections of the nodes
	// that name them.
	Lists []List
}

type Chain struct {
	Name string
	// Exit is an index into Spec.Nodes: a server with egress on.
	Exit int
	Pos  Pos
}

type List struct {
	Name string
	// File is relative to the spec's directory unless absolute.
	File string
	Pos  Pos
	// Ref is set by ReadLists.
	Ref netmap.BlobRef
}

type Node struct {
	Name string
	Kind netmap.NodeKind
	// IPv4 and IPv6 are invalid when Plan assigns them.
	IPv4, IPv6 netip.Addr
	Endpoints  []Address
	// Listeners are as written, or derived from Endpoints.
	Listeners []Address
	// Reality is set exactly when the server has reality endpoints.
	Reality *Reality
	// Ingress lets devices dial this server; Relay lets it sit inside a path;
	// Egress lets internet traffic leave from it.
	Ingress, Relay, Egress bool
	// Lists are indexes into Spec.Lists.
	Lists []int
	// Chains are indexes into Spec.Chains: those a device gets besides the
	// ones the space's rules and presets use.
	Chains []int
	// LinkMTU is the MTU of the network under the node's links in IPv6
	// terms (the largest IPv6 packet it carries: an IPv4 path MTU plus
	// 20); 0 when not written. Only datagram transports (udp) budget on it.
	LinkMTU int
	Pos     Pos
}

func (n Node) settings() *netmap.NodeSettings {
	return &netmap.NodeSettings{Kind: n.Kind, AllowIngress: n.Ingress, AllowRelay: n.Relay, AllowEgress: n.Egress}
}

// Reality is what a server's reality listeners imitate. Target is the
// camouflage site; dialers ask for the first server name.
type Reality struct {
	Target      netip.AddrPort
	ServerNames []string
	Pos         Pos
}

// Address is written transport://ip:port.
type Address struct {
	Transport string
	AddrPort  netip.AddrPort
}

func (a Address) String() string { return a.Transport + "://" + a.AddrPort.String() }

// Path's ends are WireGuard peers of each other; the nodes in between relay.
type Path struct {
	// Nodes are indexes into Spec.Nodes; Hops are where each was written.
	Nodes []int
	Hops  []Pos
	Pos   Pos
	// Fastest: the first node, a device, picks the fastest second one.
	Fastest bool
}

// Pos is 1-based; zero when unknown.
type Pos struct{ Line, Col int }

type Error struct {
	File string
	Pos  Pos
	Msg  string
	// Err may be nil.
	Err error
}

func (e *Error) Unwrap() error { return e.Err }

func (e *Error) Error() string {
	if e.Pos.Line == 0 {
		return e.File + ": " + e.Msg
	}
	return fmt.Sprintf("%s:%d:%d: %s", e.File, e.Pos.Line, e.Pos.Col, e.Msg)
}

var (
	varRefRE  = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	reserved  = []string{"space", "recovery"} // key file names of the space
	maxErrors = 20
)

// CheckName holds a node's name to overlay names' rules even when the space has
// no name; it names the node's key files too.
func CheckName(name string) error {
	if err := netmap.CheckLabel(name); err != nil {
		return fmt.Errorf("node %w", err)
	}
	if slices.Contains(reserved, name) {
		return fmt.Errorf("node name %q is reserved for the space's key files", name)
	}
	return nil
}

// ParseSpec replaces ${NAME} in a value by lookup(NAME), so a spec can take
// addresses known only at run time. The error lists every problem found.
func ParseSpec(file string, data []byte, lookup func(string) (string, bool)) (*Spec, error) {
	var raw rawSpec
	if err := yaml.UnmarshalWithOptions(data, &raw, yaml.Strict()); err != nil {
		return nil, decodeError(file, err)
	}
	c := checker{file: file, lookup: lookup}
	s := c.spec(&raw)
	if len(c.errs) > 0 {
		return nil, errors.Join(c.errs...)
	}
	return s, nil
}

func decodeError(file string, err error) error {
	var located *Error
	if errors.As(err, &located) {
		e := *located
		e.File = file
		return &e
	}
	var ye yaml.Error
	if errors.As(err, &ye) {
		e := &Error{File: file, Msg: ye.GetMessage()}
		if t := ye.GetToken(); t != nil && t.Position != nil {
			e.Pos = Pos{t.Position.Line, t.Position.Column}
		}
		return e
	}
	return &Error{File: file, Msg: err.Error()}
}

type rawSpec struct {
	Lab   scalar `yaml:"lab"`
	Space struct {
		Name scalar `yaml:"name"`
		IPv4 scalar `yaml:"ipv4"`
		IPv6 scalar `yaml:"ipv6"`
	} `yaml:"space"`
	Lists   []rawList  `yaml:"lists"`
	Nodes   []rawNode  `yaml:"nodes"`
	Paths   []rawPath  `yaml:"paths"`
	Rules   []scalar   `yaml:"rules"`
	Chains  []rawChain `yaml:"chains"`
	Presets rawPresets `yaml:"presets"`
}

type rawChain struct {
	pos  Pos
	Name scalar `yaml:"name"`
	Exit scalar `yaml:"exit"`
}

func (c *rawChain) UnmarshalYAML(node ast.Node) error {
	type fields rawChain // without this method
	var f fields
	if err := yaml.NodeToValue(node, &f, yaml.Strict()); err != nil {
		return err
	}
	*c = rawChain(f)
	c.pos = posOf(node)
	return nil
}

type rawList struct {
	pos  Pos
	Name scalar `yaml:"name"`
	File scalar `yaml:"file"`
}

func (l *rawList) UnmarshalYAML(node ast.Node) error {
	type fields rawList // without this method
	var f fields
	if err := yaml.NodeToValue(node, &f, yaml.Strict()); err != nil {
		return err
	}
	*l = rawList(f)
	l.pos = posOf(node)
	return nil
}

type rawNode struct {
	pos       Pos
	Name      scalar      `yaml:"name"`
	Kind      scalar      `yaml:"kind"`
	IPv4      scalar      `yaml:"ipv4"`
	IPv6      scalar      `yaml:"ipv6"`
	Endpoints []scalar    `yaml:"endpoints"`
	Listen    []scalar    `yaml:"listen"`
	Reality   *rawReality `yaml:"reality"`
	Ingress   scalar      `yaml:"ingress"`
	Relay     scalar      `yaml:"relay"`
	Egress    scalar      `yaml:"egress"`
	Lists     []scalar    `yaml:"lists"`
	Chains    []scalar    `yaml:"chains"`
	LinkMTU   scalar      `yaml:"link_mtu"`
}

type rawReality struct {
	pos         Pos
	Target      scalar   `yaml:"target"`
	ServerNames []scalar `yaml:"server_names"`
}

func (r *rawReality) UnmarshalYAML(node ast.Node) error {
	type fields rawReality // without this method
	var f fields
	if err := yaml.NodeToValue(node, &f, yaml.Strict()); err != nil {
		return err
	}
	*r = rawReality(f)
	r.pos = posOf(node)
	return nil
}

func (n *rawNode) UnmarshalYAML(node ast.Node) error {
	type fields rawNode // without this method
	var f fields
	if err := yaml.NodeToValue(node, &f, yaml.Strict()); err != nil {
		return err
	}
	*n = rawNode(f)
	n.pos = posOf(node)
	return nil
}

type rawPath struct {
	pos  Pos
	hops []rawHop
}

// rawHop is one node, or a list of them: in the order to use, or in a mapping
// under fastest.
type rawHop struct {
	pos           Pos
	list, fastest bool
	nodes         []scalar
}

func (h *rawHop) UnmarshalYAML(node ast.Node) error {
	h.pos = posOf(node)
	if _, h.fastest = node.(ast.MapNode); h.fastest {
		var f struct {
			Fastest []scalar `yaml:"fastest"`
		}
		err := yaml.NodeToValue(node, &f, yaml.Strict())
		h.list, h.nodes = true, f.Fastest
		return err
	}
	if _, h.list = node.(*ast.SequenceNode); h.list {
		return yaml.NodeToValue(node, &h.nodes, yaml.Strict())
	}
	h.nodes = make([]scalar, 1)
	return h.nodes[0].UnmarshalYAML(node)
}

func (p *rawPath) UnmarshalYAML(node ast.Node) error {
	p.pos = posOf(node)
	if _, ok := node.(*ast.SequenceNode); !ok {
		return &Error{Pos: p.pos, Msg: "a path is a list of node names, e.g. [device-a, server-1, device-b] or [device-a, [server-1, server-2], server-3]"}
	}
	return yaml.NodeToValue(node, &p.hops, yaml.Strict())
}

type scalar struct {
	text string
	pos  Pos
}

func (s *scalar) UnmarshalYAML(node ast.Node) error {
	s.pos = posOf(node)
	switch n := node.(type) {
	case *ast.NullNode:
		s.pos = Pos{} // as if absent
	case *ast.StringNode:
		s.text = n.Value
	case ast.ScalarNode:
		s.text = n.GetToken().Value
	default:
		return &Error{Pos: s.pos, Msg: fmt.Sprintf("expected a single value, found a %s", node.Type())}
	}
	return nil
}

func (s scalar) set() bool { return s.pos.Line != 0 }

func posOf(n ast.Node) Pos {
	// A mapping's own token is its first ':'; point at its first key instead.
	if m, ok := n.(*ast.MappingNode); ok && len(m.Values) > 0 {
		n = m.Values[0].Key
	}
	if t := n.GetToken(); t != nil && t.Position != nil {
		return Pos{t.Position.Line, t.Position.Column}
	}
	return Pos{}
}

type checker struct {
	file   string
	lookup func(string) (string, bool)
	errs   []error
}

func (c *checker) errorf(pos Pos, format string, args ...any) {
	if len(c.errs) == maxErrors {
		c.errs = append(c.errs, &Error{File: c.file, Msg: "too many errors"})
	}
	if len(c.errs) > maxErrors {
		return
	}
	c.errs = append(c.errs, &Error{File: c.file, Pos: pos, Msg: fmt.Sprintf(format, args...)})
}

// value replaces ${NAME} references, and records an error when it can't.
func (c *checker) value(s scalar) (string, bool) {
	ok := true
	text := varRefRE.ReplaceAllStringFunc(s.text, func(ref string) string {
		name := ref[2 : len(ref)-1]
		v, found := "", false
		if c.lookup != nil {
			v, found = c.lookup(name)
		}
		if !found || v == "" {
			c.errorf(s.pos, "%s is not set", ref)
			ok = false
		}
		return v
	})
	if ok && strings.Contains(text, "${") {
		c.errorf(s.pos, "malformed variable in %q: write ${NAME} with letters, digits and underscores", s.text)
		ok = false
	}
	return text, ok
}

func (c *checker) spec(raw *rawSpec) *Spec {
	s := &Spec{File: c.file, IPv4Network: netmap.CGNAT}
	// As written, never from ${NAME}: the spec itself says it is a lab's.
	switch v := raw.Lab; {
	case !v.set(), v.text == "false":
	case v.text == "true":
		s.Lab = true
	default:
		c.errorf(v.pos, "lab %q is neither true nor false", v.text)
	}
	if v := raw.Space.IPv4; v.set() {
		if text, ok := c.value(v); ok {
			p, err := netip.ParsePrefix(text)
			switch {
			case err != nil || !p.Addr().Is4():
				c.errorf(v.pos, "space ipv4 %q is not an IPv4 network like 100.64.0.0/24", text)
			case p != p.Masked():
				c.errorf(v.pos, "space ipv4 %v is not a network address (%v is)", p, p.Masked())
			case !netmap.IsOverlayIPv4(p):
				c.errorf(v.pos, "space ipv4 %v is not inside %v", p, netmap.CGNAT)
			default:
				s.IPv4Network = p
			}
		}
	}
	if v := raw.Space.IPv6; v.set() {
		if text, ok := c.value(v); ok {
			p, err := netip.ParsePrefix(text)
			switch {
			case err != nil || !p.Addr().Is6() || p.Addr().Is4In6() || p.Addr().Zone() != "":
				c.errorf(v.pos, "space ipv6 %q is not an IPv6 network like fd12:3456:789a::/48", text)
			case p != p.Masked():
				c.errorf(v.pos, "space ipv6 %v is not a network address (%v is)", p, p.Masked())
			case !netmap.IsOverlayIPv6(p):
				c.errorf(v.pos, "space ipv6 %v is not a /48 inside %v", p, netmap.ULA)
			default:
				s.IPv6Network = p
			}
		}
	}

	listByName := c.lists(s, raw.Lists)
	if len(raw.Nodes) == 0 {
		c.errorf(Pos{}, "no nodes")
	}
	byName := map[string]int{}
	ipv4s, ipv6s := map[netip.Addr]string{}, map[netip.Addr]string{}
	for _, rn := range raw.Nodes {
		n := c.node(s, rn, ipv4s, ipv6s)
		n.Lists = c.nodeRefs(n.Name, "list", rn.Lists, listByName)
		if n.Name != "" {
			if _, dup := byName[n.Name]; dup {
				c.errorf(rn.Name.pos, "node %q is declared twice", n.Name)
			} else {
				byName[n.Name] = len(s.Nodes)
			}
		}
		s.Nodes = append(s.Nodes, n)
	}
	c.paths(s, raw.Paths, byName)
	c.spaceName(s, raw)
	c.rules(s, raw, byName, listByName)
	c.presets(s, raw, listByName)
	return s
}

func (c *checker) spaceName(s *Spec, raw *rawSpec) {
	v := raw.Space.Name
	if !v.set() {
		return
	}
	text, ok := c.value(v)
	if !ok {
		return
	}
	if err := netmap.CheckLabel(text); err != nil {
		c.errorf(v.pos, "space %v", err)
		return
	}
	s.SpaceName = text
}

func (c *checker) rules(s *Spec, raw *rawSpec, byName, listByName map[string]int) {
	chains := c.chains(s, raw.Chains, byName)
	for i, rn := range raw.Nodes {
		n := &s.Nodes[i]
		if len(rn.Chains) > 0 && n.Kind == netmap.NodeServer {
			c.errorf(rn.Chains[0].pos, "%s: a server has no chains setting: it is a device's", n.Name)
			continue
		}
		n.Chains = c.nodeRefs(n.Name, "chain", rn.Chains, chains)
	}
	for _, v := range raw.Rules {
		text, ok := c.value(v)
		if !ok {
			continue
		}
		r, err := netmap.ParseRule(text)
		switch {
		case err != nil:
			c.errorf(v.pos, "rule: %v", err)
		case r.Match.Kind == netmap.MatchGeoSite:
			c.errorf(v.pos, "rule %s: geosite lists aren't in specs yet", r)
		case r.Match.NamesAList() && !hasKey(listByName, r.Match.Value):
			c.errorf(v.pos, "rule %s: no list %s (declare it under lists)", r, r.Match.Value)
		case r.Action.Kind == netmap.ActionChain && !hasKey(chains, r.Action.Chain):
			c.errorf(v.pos, "rule %s: no chain %s (declare it under chains)", r, r.Action.Chain)
		default:
			s.Rules = append(s.Rules, r)
		}
	}
	if n := len(raw.Rules); n > 0 && len(s.Rules) == n && !netmap.EndsWithDefault(s.Rules) {
		c.errorf(raw.Rules[n-1].pos, "the last rule must match default, so every destination has an action")
	}
}

// chains returns the indexes of the names declared. A chain whose exit is wrong
// still counts, so what names it isn't reported too.
func (c *checker) chains(s *Spec, raw []rawChain, byName map[string]int) map[string]int {
	chains := map[string]int{}
	for _, rc := range raw {
		ch := Chain{Pos: rc.pos}
		name, nameOK := c.value(rc.Name)
		switch {
		case !rc.Name.set():
			c.errorf(rc.pos, "chain without a name")
			nameOK = false
		case !nameOK:
		case netmap.CheckChainName(name) != nil:
			c.errorf(rc.Name.pos, "%v", netmap.CheckChainName(name))
			nameOK = false
		case hasKey(chains, name):
			c.errorf(rc.Name.pos, "chain %q is declared twice", name)
			nameOK = false
		}
		exit, exitOK := c.value(rc.Exit)
		i, known := byName[exit]
		switch {
		case !rc.Exit.set():
			c.errorf(rc.pos, "chain %s: exit is missing (a server with egress: true)", name)
			exitOK = false
		case !exitOK:
		case !known:
			c.errorf(rc.Exit.pos, "chain %s: unknown node %q", name, exit)
			exitOK = false
		case !s.Nodes[i].settings().MayEndAChain():
			c.errorf(rc.Exit.pos, "chain %s: %s is not a server with egress: true", name, exit)
			exitOK = false
		}
		if nameOK {
			chains[name] = len(chains)
		}
		if nameOK && exitOK {
			ch.Name, ch.Exit = name, i
			s.Chains = append(s.Chains, ch)
		}
	}
	return chains
}

func (c *checker) lists(s *Spec, raw []rawList) map[string]int {
	byName := map[string]int{}
	for _, rl := range raw {
		l := List{Pos: rl.pos}
		name, nameOK := c.value(rl.Name)
		switch {
		case !rl.Name.set():
			c.errorf(rl.pos, "list without a name")
			nameOK = false
		case !nameOK:
		case netmap.CheckListName(name) != nil:
			c.errorf(rl.Name.pos, "%v", netmap.CheckListName(name))
			nameOK = false
		}
		file, fileOK := c.value(rl.File)
		if !rl.File.set() || fileOK && file == "" {
			c.errorf(rl.pos, "list %s: file is missing (a blob `thinkpol dev lists build` wrote)", name)
			fileOK = false
		}
		if !nameOK || !fileOK {
			continue
		}
		if _, dup := byName[name]; dup {
			c.errorf(rl.Name.pos, "list %q is declared twice", name)
			continue
		}
		l.Name, l.File = name, file
		byName[name] = len(s.Lists)
		s.Lists = append(s.Lists, l)
	}
	return byName
}

// nodeRefs are a node's lists or chains (what), as indexes.
func (c *checker) nodeRefs(label, what string, raw []scalar, byName map[string]int) []int {
	var out []int
	for _, v := range raw {
		name, ok := c.value(v)
		if !ok {
			continue
		}
		i, known := byName[name]
		switch {
		case !known:
			c.errorf(v.pos, "%s: unknown %s %q (declare it under %ss)", label, what, name, what)
		case slices.Contains(out, i):
			c.errorf(v.pos, "%s: %s %q is named twice", label, what, name)
		default:
			out = append(out, i)
		}
	}
	return out
}

func (c *checker) node(s *Spec, rn rawNode, ipv4s, ipv6s map[netip.Addr]string) Node {
	n := Node{Pos: rn.pos}
	var label string
	n.Name, label = c.nodeName(rn)
	n.Kind = c.nodeKind(label, rn)
	n.IPv4 = c.nodeIPv4(s, label, rn.IPv4, ipv4s)
	n.IPv6 = c.nodeIPv6(s, label, rn.IPv6, ipv6s)
	n.Ingress = c.setting(label, "ingress", rn.Ingress, n.Kind)
	n.Relay = c.setting(label, "relay", rn.Relay, n.Kind)
	n.Egress = c.setting(label, "egress", rn.Egress, n.Kind)
	n.LinkMTU = c.linkMTU(label, rn.LinkMTU)
	c.nodeAddresses(&n, label, rn)
	n.Reality = c.nodeReality(n, label, rn)
	return n
}

func (c *checker) nodeReality(n Node, label string, rn rawNode) *Reality {
	hasEndpoints := slices.ContainsFunc(n.Endpoints, func(e Address) bool { return e.Transport == reality.Name })
	raw := rn.Reality
	switch {
	case raw == nil && hasEndpoints:
		c.errorf(rn.pos, "%s: reality endpoints need reality: {target: ip:port, server_names: [...]}", label)
		return nil
	case raw == nil:
		return nil
	case !hasEndpoints:
		c.errorf(raw.pos, "%s: reality settings without reality endpoints", label)
		return nil
	}
	r := &Reality{Pos: raw.pos}
	ok := true
	if !raw.Target.set() {
		c.errorf(raw.pos, "%s: reality: target is missing (the camouflage site, ip:port)", label)
		ok = false
	} else if text, vok := c.value(raw.Target); !vok {
		ok = false
	} else if ap, err := transport.ParseEndpoint(text); err != nil {
		c.errorf(raw.Target.pos, "%s: reality target: %v (an IP literal and port: nodes never resolve names)", label, err)
		ok = false
	} else {
		r.Target = ap
	}
	if len(raw.ServerNames) == 0 {
		c.errorf(raw.pos, "%s: reality: server_names is missing (the names the target serves)", label)
		ok = false
	}
	for _, v := range raw.ServerNames {
		text, vok := c.value(v)
		switch {
		case !vok:
			ok = false
		case text == "":
			c.errorf(v.pos, "%s: reality: an empty server name", label)
			ok = false
		case slices.Contains(r.ServerNames, text):
			c.errorf(v.pos, "%s: reality: server name %q is listed twice", label, text)
			ok = false
		default:
			r.ServerNames = append(r.ServerNames, text)
		}
	}
	if !ok {
		return nil
	}
	return r
}

// nodeName also returns the label the node's errors are reported under.
func (c *checker) nodeName(rn rawNode) (name, label string) {
	if !rn.Name.set() {
		c.errorf(rn.pos, "node without a name")
	} else if text, ok := c.value(rn.Name); ok {
		if err := CheckName(text); err != nil {
			c.errorf(rn.Name.pos, "%v", err)
		} else {
			name = text
		}
	}
	label = name
	if label == "" {
		label = "node"
		if rn.Name.text != "" {
			label = rn.Name.text
		}
	}
	return name, label
}

func (c *checker) nodeKind(label string, rn rawNode) netmap.NodeKind {
	switch kind, ok := c.value(rn.Kind); {
	case !rn.Kind.set():
		c.errorf(rn.pos, "%s: kind is missing (server or device)", label)
	case !ok:
	case kind == "server":
		return netmap.NodeServer
	case kind == "device":
		return netmap.NodeDevice
	default:
		c.errorf(rn.Kind.pos, "%s: kind %q is neither server nor device", label, kind)
	}
	return 0
}

func (c *checker) nodeIPv4(s *Spec, label string, v scalar, ipv4s map[netip.Addr]string) netip.Addr {
	if !v.set() {
		return netip.Addr{}
	}
	text, ok := c.value(v)
	if !ok {
		return netip.Addr{}
	}
	a, err := netip.ParseAddr(text)
	switch {
	case err != nil || !a.Is4():
		c.errorf(v.pos, "%s: ipv4 %q is not an IPv4 address", label, text)
	case !s.IPv4Network.Contains(a) || a == s.IPv4Network.Addr():
		c.errorf(v.pos, "%s: ipv4 %v is not a host address in %v", label, a, s.IPv4Network)
	case ipv4s[a] != "":
		c.errorf(v.pos, "%s: ipv4 %v is taken by %s", label, a, ipv4s[a])
	default:
		ipv4s[a] = label
		return a
	}
	return netip.Addr{}
}

func (c *checker) nodeIPv6(s *Spec, label string, v scalar, ipv6s map[netip.Addr]string) netip.Addr {
	if !v.set() {
		return netip.Addr{}
	}
	text, ok := c.value(v)
	if !ok {
		return netip.Addr{}
	}
	a, err := netip.ParseAddr(text)
	switch {
	case err != nil || !a.Is6() || a.Is4In6() || a.Zone() != "":
		c.errorf(v.pos, "%s: ipv6 %q is not an IPv6 address", label, text)
	case !s.IPv6Network.IsValid():
		c.errorf(v.pos, "%s: a fixed ipv6 needs the space's ipv6 network in the spec", label)
	case !s.IPv6Network.Contains(a) || a == s.IPv6Network.Addr():
		c.errorf(v.pos, "%s: ipv6 %v is not a host address in %v", label, a, s.IPv6Network)
	case ipv6s[a] != "":
		c.errorf(v.pos, "%s: ipv6 %v is taken by %s", label, a, ipv6s[a])
	default:
		ipv6s[a] = label
		return a
	}
	return netip.Addr{}
}

// nodeAddresses derives listeners not given from the endpoints; given ones must
// cover every endpoint's transport and address family.
func (c *checker) nodeAddresses(n *Node, label string, rn rawNode) {
	if n.Kind == netmap.NodeDevice && (rn.Endpoints != nil || rn.Listen != nil) {
		at := rn.pos
		if len(rn.Endpoints) > 0 {
			at = rn.Endpoints[0].pos
		} else if len(rn.Listen) > 0 {
			at = rn.Listen[0].pos
		}
		c.errorf(at, "%s: a device has no endpoints or listeners: it dials servers", label)
		return
	}
	n.Endpoints = c.addresses(label, "endpoint", rn.Endpoints, true)
	if rn.Listen == nil {
		n.Listeners = listenersFor(n.Endpoints)
		return
	}
	n.Listeners = c.addresses(label, "listener", rn.Listen, false)
	at := rn.pos
	if len(rn.Listen) > 0 {
		at = rn.Listen[0].pos
	}
	for _, e := range n.Endpoints {
		if !slices.ContainsFunc(n.Listeners, func(l Address) bool { return l.Transport == e.Transport && is6(l) == is6(e) }) {
			c.errorf(at, "%s: endpoint %v has no %s listener of its address family", label, e, e.Transport)
		}
	}
}

// linkMTU: below dataplane.MinLinkMTU an unshaped udp link leaves the overlay
// less than its minimum.
func (c *checker) linkMTU(label string, v scalar) int {
	if !v.set() {
		return 0
	}
	text, ok := c.value(v)
	if !ok {
		return 0
	}
	mtu, err := strconv.Atoi(text)
	if err != nil || mtu < dataplane.MinLinkMTU || mtu > 65535 {
		c.errorf(v.pos, "%s: link_mtu %q: want %d to 65535", label, text, dataplane.MinLinkMTU)
		return 0
	}
	return mtu
}

func (c *checker) setting(label, what string, v scalar, kind netmap.NodeKind) bool {
	if !v.set() {
		return false
	}
	text, ok := c.value(v)
	if !ok {
		return false
	}
	var on bool
	switch text {
	case "true":
		on = true
	case "false":
	default:
		c.errorf(v.pos, "%s: %s %q is neither true nor false", label, what, text)
		return false
	}
	if kind == netmap.NodeDevice {
		c.errorf(v.pos, "%s: a device has no %s setting: it is a server's", label, what)
		return false
	}
	return on
}

func is6(a Address) bool { return a.AddrPort.Addr().Is6() }

func listenersFor(endpoints []Address) []Address {
	var ls []Address
	for _, e := range endpoints {
		every := netip.IPv4Unspecified()
		if is6(e) {
			every = netip.IPv6Unspecified()
		}
		l := Address{e.Transport, netip.AddrPortFrom(every, e.AddrPort.Port())}
		if !slices.Contains(ls, l) {
			ls = append(ls, l)
		}
	}
	return ls
}

func (c *checker) addresses(label, what string, raw []scalar, dial bool) []Address {
	var out []Address
	for _, v := range raw {
		text, ok := c.value(v)
		if !ok {
			continue
		}
		a, err := parseAddress(text)
		switch {
		case err != nil:
			c.errorf(v.pos, "%s: %s %v", label, what, err)
		case dial && a.AddrPort.Addr().IsUnspecified():
			c.errorf(v.pos, "%s: endpoint %v has no address to dial (listen: binds every address)", label, a)
		case slices.Contains(out, a):
			c.errorf(v.pos, "%s: %s %v is listed twice", label, what, a)
		default:
			out = append(out, a)
		}
	}
	return out
}

func parseAddress(text string) (Address, error) {
	name, rest, ok := strings.Cut(text, "://")
	if !ok {
		return Address{}, fmt.Errorf("%q: write transport://ip:port, e.g. udp://192.0.2.1:4500 or udp://[2001:db8::1]:4500", text)
	}
	if _, ok := transports[name]; !ok {
		return Address{}, fmt.Errorf("%q: unknown transport %q (known: %s)", text, name, strings.Join(transportNames(), ", "))
	}
	ap, err := netip.ParseAddrPort(rest)
	switch {
	case err != nil:
		return Address{}, fmt.Errorf("%q: %q is not an IP literal with a port (no host names: nodes never resolve names)", text, rest)
	case ap.Addr().Zone() != "":
		return Address{}, fmt.Errorf("%q: no zones in map addresses", text)
	case ap.Addr().Is4In6():
		return Address{}, fmt.Errorf("%q: write an IPv4 address as IPv4, not IPv4-mapped IPv6", text)
	case ap.Port() == 0:
		return Address{}, fmt.Errorf("%q: port 0", text)
	}
	return Address{name, ap}, nil
}

// paths writes out a path with lists as one path per combination, the first
// members first: the order each hop's members are used in.
func (c *checker) paths(s *Spec, raw []rawPath, byName map[string]int) {
	seen := map[string]Pos{}
	for _, rp := range raw {
		if len(rp.hops) < 2 {
			c.errorf(rp.pos, "a path needs at least two nodes, its two ends")
			continue
		}
		hops, ok := c.pathHops(s, rp, byName)
		if !ok {
			continue
		}
		var paths []Path
		for _, p := range combinations(hops) {
			p.Pos, p.Fastest = rp.pos, rp.hops[1].fastest
			reversed := slices.Clone(p.Nodes)
			slices.Reverse(reversed)
			key, reverse := fmt.Sprint(p.Nodes), fmt.Sprint(reversed)
			if at, dup := seen[key]; dup {
				c.errorf(rp.pos, "same path as line %d", at.Line)
				ok = false
				break
			} else if at, dup := seen[reverse]; dup {
				c.errorf(rp.pos, "same path as line %d, reversed", at.Line)
				ok = false
				break
			}
			seen[key] = rp.pos
			paths = append(paths, p)
		}
		if ok {
			s.Paths = append(s.Paths, paths...)
		}
	}
}

// member is a node of a hop, by its index in Spec.Nodes.
type member struct {
	node int
	pos  Pos
}

// pathHops checks every member of every hop.
func (c *checker) pathHops(s *Spec, rp rawPath, byName map[string]int) ([][]member, bool) {
	ok := true
	fail := func(pos Pos, format string, args ...any) {
		c.errorf(pos, format, args...)
		ok = false
	}
	hops := make([][]member, len(rp.hops))
	taken := map[int]bool{}
	for k, h := range rp.hops {
		switch end := k == 0 || k == len(rp.hops)-1; {
		case h.list && end:
			fail(h.pos, "a path's end is one node: only the hops in between can be lists")
			continue
		case len(h.nodes) == 0:
			fail(h.pos, "an empty list of nodes")
		case h.fastest && k != 1:
			fail(h.pos, "fastest is for the entries of a device: the hop after the path's first node")
		}
		for _, v := range h.nodes {
			name, valid := c.value(v)
			i, known := byName[name]
			switch {
			case !valid:
				ok = false
			case !known:
				fail(v.pos, "unknown node %q", name)
			case taken[i]:
				fail(v.pos, "%s appears twice in one path", name)
			default:
				taken[i] = true
				hops[k] = append(hops[k], member{i, v.pos})
			}
		}
	}
	if !ok {
		return nil, false
	}
	if from, to := s.Nodes[hops[0][0].node], s.Nodes[hops[len(hops)-1][0].node]; rp.hops[1].fastest && (from.Kind != netmap.NodeDevice || to.Kind != netmap.NodeServer) {
		fail(rp.hops[1].pos, "fastest needs a path from a device to a server: the device picks, and the server follows")
	}
	for _, h := range hops[1 : len(hops)-1] {
		for _, m := range h {
			switch n := s.Nodes[m.node]; {
			case n.Kind != netmap.NodeServer:
				fail(m.pos, "%s is a device and can't relay: only servers sit inside a path", n.Name)
			case !n.Relay:
				fail(m.pos, "%s has relay off, so no path goes through it (relay: true lets it forward)", n.Name)
			}
		}
	}
	// A device dials its neighbours on the path, and gets their addresses.
	for _, end := range [][2]int{{0, 1}, {len(hops) - 1, len(hops) - 2}} {
		dev := s.Nodes[hops[end[0]][0].node]
		for _, m := range hops[end[1]] {
			if next := s.Nodes[m.node]; dev.Kind == netmap.NodeDevice && !netmap.MayLink(dev.settings(), next.settings()) {
				fail(m.pos, "%s has ingress off, so %s can't connect to it (ingress: true lets devices in)", next.Name, dev.Name)
			}
		}
	}
	return hops, ok
}

func combinations(hops [][]member) []Path {
	paths := []Path{{}}
	for _, h := range hops {
		var longer []Path
		for _, p := range paths {
			for _, m := range h {
				longer = append(longer, Path{Nodes: append(slices.Clone(p.Nodes), m.node), Hops: append(slices.Clone(p.Hops), m.pos)})
			}
		}
		paths = longer
	}
	return paths
}

func hasKey[V any](m map[string]V, k string) bool {
	_, ok := m[k]
	return ok
}
