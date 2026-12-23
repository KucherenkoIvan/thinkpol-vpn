package devmap

import (
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

// secretSize is the length of the link secret Plan makes: udp's is the shared
// secret, reality's the short id (credential and verifier).
var transports = map[string]struct {
	t          transport.Transport
	secretSize int
}{
	udp.Name:     {udp.New(udp.Options{}), udp.MinSecretSize},
	reality.Name: {reality.New(reality.Options{}), reality.ShortIDSize},
}

func transportNames() []string { return slices.Sorted(maps.Keys(transports)) }

// Link is a pair of neighbours on paths: From dials To.
type Link struct{ From, To int }

// Links derives who dials whom from a spec's paths: the node without endpoints
// (a device) dials the one with; when both have them, the one declared first.
func Links(s *Spec) ([]Link, error) {
	var links []Link
	var errs []error
	linked := map[[2]int]bool{}
	for _, p := range s.Paths {
		for k := 1; k < len(p.Nodes); k++ {
			x, y := p.Nodes[k-1], p.Nodes[k]
			if linked[[2]int{x, y}] || linked[[2]int{y, x}] {
				continue
			}
			linked[[2]int{x, y}] = true
			xe, ye := len(s.Nodes[x].Endpoints) > 0, len(s.Nodes[y].Endpoints) > 0
			switch {
			case ye && (!xe || x < y):
				links = append(links, Link{From: x, To: y})
			case xe:
				links = append(links, Link{From: y, To: x})
			default:
				errs = append(errs, &Error{File: s.File, Pos: p.Hops[k], Msg: fmt.Sprintf(
					"neither %s nor %s has endpoints, so neither can dial the other", s.Nodes[x].Name, s.Nodes[y].Name)})
			}
		}
	}
	return links, errors.Join(errs...)
}

// Plan returns recipients in the spec's node order (see the package doc for the
// rules). Nil secrets are fresh on every call.
func Plan(s *Spec, k Keys, version uint64, secrets Secrets) (netmap.Contents, Names, error) {
	if secrets == nil {
		secrets = RandomSecrets(nil)
	}
	if version == 0 || version > netmap.MaxVersion {
		return netmap.Contents{}, nil, fmt.Errorf("map version %d: must be from 1 to %d", version, uint64(netmap.MaxVersion))
	}
	s = s.withNeededPaths()
	p := &planner{s: s, k: k, secrets: secrets}
	// Each phase needs what the one before it built.
	if err := p.resolveNodes(); err != nil {
		return netmap.Contents{}, nil, err
	}
	links, err := Links(s)
	if err != nil {
		return netmap.Contents{}, nil, err
	}
	p.links = links
	if err := p.assignAddresses(); err != nil {
		return netmap.Contents{}, nil, err
	}
	if err := p.makeRealityKeys(); err != nil {
		return netmap.Contents{}, nil, err
	}
	if err := p.writeSections(); err != nil {
		return netmap.Contents{}, nil, err
	}
	if err := p.addPeersAndRoutes(); err != nil {
		return netmap.Contents{}, nil, err
	}
	if err := p.addLinkSecrets(); err != nil {
		return netmap.Contents{}, nil, err
	}
	p.limitOverlayMTUs()
	if err := p.addDeviceSettings(); err != nil {
		return netmap.Contents{}, nil, err
	}

	c := netmap.Contents{SpaceID: k.Space, Version: version, RecoveryKey: k.RecoveryKey, Blobs: p.header}
	for i, n := range s.Nodes {
		if err := checkWithTransports(p.sections[i]); err != nil {
			return netmap.Contents{}, nil, p.fail(n, "%v", err)
		}
		c.Recipients = append(c.Recipients, netmap.Recipient{Key: k.Nodes[n.Name].Map, Section: p.sections[i]})
	}
	return c, p.names, nil
}

type planner struct {
	s       *Spec
	k       Keys
	secrets Secrets

	ids      []netmap.NodeID
	names    Names
	keys     map[netmap.NodePublicKey]string // the nodes' names, by map key
	links    []Link
	v4, v6   netip.Prefix
	ipv4     []netip.Addr
	ipv6     []netip.Addr
	sections []netmap.Section
	header   []netmap.BlobRef
	// budgets are the overlay MTUs the links leave, by both ends in both orders.
	budgets map[[2]int]int
	// By node index: fresh per build, like link secrets.
	realityKeys map[int]*ecdh.PrivateKey
}

func (p *planner) fail(n Node, format string, args ...any) error {
	return &Error{File: p.s.File, Pos: n.Pos, Msg: n.Name + ": " + fmt.Sprintf(format, args...)}
}

// chainsOf are the chains a device gets: those the space's rules and presets use,
// and those the spec allows it.
func (s *Spec) chainsOf(n Node) []Chain {
	var out []Chain
	for i, ch := range s.Chains {
		if ch.Name == s.Presets.Chain || slices.Contains(n.Chains, i) ||
			slices.ContainsFunc(s.Rules, func(r netmap.Rule) bool { return r.Action == netmap.ToChain(ch.Name) }) {
			out = append(out, ch)
		}
	}
	return out
}

// withNeededPaths leaves out devices' paths to the exits of chains they don't
// get, so a seized device gives away no exit it had no use for.
func (s *Spec) withNeededPaths() *Spec {
	hidden := func(dev, peer int) bool {
		endsAtPeer := func(ch Chain) bool { return ch.Exit == peer }
		return s.Nodes[dev].Kind == netmap.NodeDevice && slices.ContainsFunc(s.Chains, endsAtPeer) &&
			!slices.ContainsFunc(s.chainsOf(s.Nodes[dev]), endsAtPeer)
	}
	out := *s
	out.Paths = slices.DeleteFunc(slices.Clone(s.Paths), func(p Path) bool {
		a, b := p.Nodes[0], p.Nodes[len(p.Nodes)-1]
		return hidden(a, b) || hidden(b, a)
	})
	return &out
}

func (p *planner) resolveNodes() error {
	s := p.s
	p.ids = make([]netmap.NodeID, len(s.Nodes))
	p.names = Names{}
	p.keys = map[netmap.NodePublicKey]string{}
	for i, n := range s.Nodes {
		pub, ok := p.k.Nodes[n.Name]
		if !ok {
			return p.fail(n, "no public keys")
		}
		if other, taken := p.keys[pub.Map]; taken {
			return p.fail(n, "has the same keys as %s", other)
		}
		if other, taken := p.names[pub.ID]; taken {
			return p.fail(n, "has the same node id as %s", other)
		}
		p.ids[i] = pub.ID
		p.names[pub.ID], p.keys[pub.Map] = n.Name, n.Name
	}
	return nil
}

func (p *planner) assignAddresses() error {
	s := p.s
	p.v4, p.v6 = s.IPv4Network, s.IPv6Network
	if !p.v6.IsValid() {
		p.v6 = p.k.IPv6Network
	}
	var err error
	if p.ipv4, err = assign(s, p.v4, func(n Node) netip.Addr { return n.IPv4 }); err != nil {
		return err
	}
	if p.ipv6, err = assign(s, p.v6, func(n Node) netip.Addr { return n.IPv6 }); err != nil {
		return err
	}
	return nil
}

func (p *planner) writeSections() error {
	s := p.s
	p.sections = make([]netmap.Section, len(s.Nodes))
	for i, n := range s.Nodes {
		node := netmap.NodeSettings{
			ID: p.ids[i], Kind: n.Kind, IPv4: p.ipv4[i], IPv6: p.ipv6[i], IPv4Network: p.v4, IPv6Network: p.v6,
			AllowIngress: n.Ingress, AllowRelay: n.Relay, AllowEgress: n.Egress,
		}
		for _, l := range n.Listeners {
			nl := netmap.Listener{Transport: l.Transport, Address: l.AddrPort}
			if l.Transport == reality.Name {
				var err error
				if nl.Settings, err = proto.Marshal(&transportv1.RealityListenSettings{
					PrivateKey: p.realityKeys[i].Bytes(), Target: n.Reality.Target.String(), ServerNames: n.Reality.ServerNames,
				}); err != nil {
					return err
				}
			}
			node.Listeners = append(node.Listeners, nl)
		}
		p.sections[i].Node = node
		for _, l := range n.Lists {
			p.sections[i].Blobs = append(p.sections[i].Blobs, s.Lists[l].Ref)
		}
	}
	var total uint64
	for _, l := range s.Lists {
		if l.Ref.Size == 0 {
			return &Error{File: s.File, Pos: l.Pos, Msg: "list " + l.Name + ": not read (ReadLists)"}
		}
		if total += l.Ref.Size; total > blobs.ServerMaxHeldSize {
			return &Error{File: s.File, Pos: l.Pos, Msg: fmt.Sprintf("list %s: the lists together pass %d bytes, what a server holds", l.Name, blobs.ServerMaxHeldSize)}
		}
		ref := l.Ref
		ref.Name = "" // the header lists blobs unnamed
		p.header = append(p.header, ref)
	}
	return nil
}

// makeRealityKeys takes the listeners' X25519 keys from the link secrets'
// source: fresh on every build, seeded for a lab spec.
func (p *planner) makeRealityKeys() error {
	p.realityKeys = map[int]*ecdh.PrivateKey{}
	for i, n := range p.s.Nodes {
		if n.Reality == nil {
			continue
		}
		b, err := p.secrets(n.Name, n.Name, "reality listener key", reality.KeySize)
		if err != nil {
			return err
		}
		if p.realityKeys[i], err = ecdh.X25519().NewPrivateKey(b); err != nil {
			return p.fail(n, "reality key: %v", err)
		}
	}
	return nil
}

func (p *planner) endpointSettings(to int, tr string) ([]byte, error) {
	if tr != reality.Name {
		return nil, nil
	}
	return proto.Marshal(&transportv1.RealityDialSettings{
		ServerName:  p.s.Nodes[to].Reality.ServerNames[0],
		PublicKey:   p.realityKeys[to].PublicKey().Bytes(),
		Fingerprint: reality.FingerprintChrome,
	})
}

func (p *planner) addPeersAndRoutes() error {
	s := p.s
	// A path's ends are peers, each with its neighbour on the path as a first
	// hop; every node in between routes to both ends through its neighbours.
	addPeer := func(at, peer, firstHop int, fastest bool) {
		sec := &p.sections[at]
		j := slices.IndexFunc(sec.Peers, func(pp netmap.Peer) bool { return pp.ID == p.ids[peer] })
		if j < 0 {
			sec.Peers = append(sec.Peers, netmap.Peer{
				ID:           p.ids[peer],
				WireGuardKey: p.k.Nodes[s.Nodes[peer].Name].WireGuard,
				Addresses:    []netip.Addr{p.ipv4[peer], p.ipv6[peer]},
			})
			j = len(sec.Peers) - 1
		}
		if hop := (netmap.Path{FirstHop: p.ids[firstHop]}); !slices.Contains(sec.Peers[j].Paths, hop) {
			sec.Peers[j].Paths = append(sec.Peers[j].Paths, hop)
		}
		sec.Peers[j].Fastest = sec.Peers[j].Fastest || fastest
	}
	routes := forwarding{}
	for _, path := range s.Paths {
		a, b := path.Nodes[0], path.Nodes[len(path.Nodes)-1]
		addPeer(a, b, path.Nodes[1], path.Fastest)
		addPeer(b, a, path.Nodes[len(path.Nodes)-2], path.Fastest)
		for h := 1; h < len(path.Nodes)-1; h++ {
			routes.add(path.Nodes[h], b, path.Nodes[h+1], path, false)
			routes.add(path.Nodes[h], a, path.Nodes[h-1], path, path.Fastest && h == 2) // its next hop is an entry
		}
	}
	if err := routes.checkLoops(s); err != nil {
		return err
	}
	if err := routes.checkSources(s); err != nil {
		return err
	}
	for _, r := range routes {
		route := netmap.Route{Destination: p.ids[r.dest], Follow: r.follow}
		for _, h := range r.next {
			route.NextHops = append(route.NextHops, p.ids[h])
		}
		p.sections[r.at].Routes = append(p.sections[r.at].Routes, route)
	}
	return nil
}

// linkMTU is the smaller link_mtu of the two ends that set one, 0 if neither
// does.
func linkMTU(a, b Node) uint32 {
	m := max(a.LinkMTU, b.LinkMTU)
	if a.LinkMTU > 0 && b.LinkMTU > 0 {
		m = min(a.LinkMTU, b.LinkMTU)
	}
	return uint32(m) //nolint:gosec // 0, or dataplane.MinLinkMTU to 65535 (checker.linkMTU)
}

// addLinkSecrets gives both ends the same bytes: udp's shared secret and
// reality's short id are both credential and verifier.
func (p *planner) addLinkSecrets() error {
	s := p.s
	p.budgets = map[[2]int]int{}
	for _, l := range p.links {
		from, to := s.Nodes[l.From], s.Nodes[l.To]
		mtu := linkMTU(from, to)
		budget := math.MaxInt
		made := map[string][]byte{}
		link := netmap.Link{Peer: p.ids[l.To]}
		for _, e := range to.Endpoints {
			budget = min(budget, dataplane.OverlayBudget(transports[e.Transport].t, transport.Shaping{}, int(mtu)))
			secret, ok := made[e.Transport]
			if !ok {
				var err error
				if secret, err = p.secrets(from.Name, to.Name, e.Transport, transports[e.Transport].secretSize); err != nil {
					return err
				}
				made[e.Transport] = secret
				p.sections[l.To].Inbound = append(p.sections[l.To].Inbound, netmap.InboundLink{
					Peer: p.ids[l.From], PeerKind: from.Kind, Transport: e.Transport, Credential: secret, LinkMTU: mtu,
				})
			}
			settings, err := p.endpointSettings(l.To, e.Transport)
			if err != nil {
				return err
			}
			link.Endpoints = append(link.Endpoints, netmap.Endpoint{Transport: e.Transport, Address: e.AddrPort, Credential: secret, Settings: settings, LinkMTU: mtu})
		}
		p.sections[l.From].Links = append(p.sections[l.From].Links, link)
		p.budgets[[2]int{l.From, l.To}], p.budgets[[2]int{l.To, l.From}] = budget, budget
	}
	return nil
}

// limitOverlayMTUs gives both ends of a path what the links between servers
// beyond their own carry: a relay drops what is too long for its next link
// without a word back. Devices' links further on are left out: TCP fits both
// ends' own MTUs.
func (p *planner) limitOverlayMTUs() {
	for _, path := range p.s.Paths {
		back := slices.Clone(path.Nodes)
		slices.Reverse(back)
		for _, hops := range [][]int{path.Nodes, back} {
			node := &p.sections[hops[0]].Node
			for h := 1; h < len(hops)-1; h++ {
				if p.s.Nodes[hops[h+1]].Kind == netmap.NodeDevice {
					continue
				}
				budget := uint32(p.budgets[[2]int{hops[h], hops[h+1]}]) //nolint:gosec // a link's MTU, checked above dataplane.MinLinkMTU
				if node.MaxOverlayMTU == 0 || budget < node.MaxOverlayMTU {
					node.MaxOverlayMTU = budget
				}
			}
		}
	}
}

// addDeviceSettings skips servers: their sections hold neither names nor rules.
func (p *planner) addDeviceSettings() error {
	s := p.s
	for i, n := range s.Nodes {
		sec := &p.sections[i]
		if n.Kind != netmap.NodeDevice {
			continue
		}
		if s.SpaceName != "" {
			sec.SpaceName, sec.Node.Name = s.SpaceName, n.Name
			for j := range sec.Peers {
				sec.Peers[j].Name = p.names[sec.Peers[j].ID]
			}
		}
		for _, r := range s.Rules {
			if r.Match.NamesAList() && !slices.ContainsFunc(n.Lists, func(l int) bool { return s.Lists[l].Name == r.Match.Value }) {
				return p.fail(n, "rule %s needs the list: add it to the node's lists", r)
			}
		}
		if l := presetsNeed(s, n); l != "" {
			return p.fail(n, "the presets' domestic list %s: add it to the node's lists", l)
		}
		sec.Rules = slices.Clone(s.Rules)
		sec.Presets = s.Presets
		for _, ch := range s.chainsOf(n) {
			if !slices.ContainsFunc(sec.Peers, func(pp netmap.Peer) bool { return pp.ID == p.ids[ch.Exit] }) {
				return p.fail(n, "no path to %s, the exit of chain %s", s.Nodes[ch.Exit].Name, ch.Name)
			}
			sec.Chains = append(sec.Chains, netmap.Chain{Name: ch.Name, Exit: p.ids[ch.Exit]})
		}
	}
	return nil
}

// forwarding is the relays' routes in order of first use: at node at, to dest,
// through next (in priority order); from is the path that introduced each hop.
type forwarding []route

type route struct {
	at, dest int
	next     []int
	follow   bool // netmap.Route.Follow
	from     []Path
}

func (f forwarding) find(at, dest int) int {
	return slices.IndexFunc(f, func(r route) bool { return r.at == at && r.dest == dest })
}

func (f *forwarding) add(at, dest, next int, from Path, follow bool) {
	j := f.find(at, dest)
	if j < 0 {
		*f = append(*f, route{at: at, dest: dest})
		j = len(*f) - 1
	}
	r := &(*f)[j]
	r.follow = r.follow || follow
	if !slices.Contains(r.next, next) {
		r.next = append(r.next, next)
		r.from = append(r.from, from)
	}
}

// checkLoops: with failover a relay may use any of its next hops, so the
// next-hop graph toward each destination must have no cycle. Two paths that
// cross the same relays in opposite directions make one.
func (f forwarding) checkLoops(s *Spec) error {
	type edge struct{ at, dest int }
	hops := map[edge]int{}
	for i, r := range f {
		hops[edge{r.at, r.dest}] = i
	}
	var errs []error
	for _, dest := range uniqueDests(f) {
		state := map[int]int{} // 0 unvisited, 1 on the stack, 2 done
		var stack []int
		var visit func(at int) []int
		visit = func(at int) []int {
			state[at] = 1
			stack = append(stack, at)
			r := f[hops[edge{at, dest}]]
			for _, n := range r.next {
				if n == dest {
					continue
				}
				switch state[n] {
				case 1:
					return append(slices.Clone(stack[slices.Index(stack, n):]), n)
				case 0:
					if cycle := visit(n); cycle != nil {
						return cycle
					}
				}
			}
			stack = stack[:len(stack)-1]
			state[at] = 2
			return nil
		}
		for _, r := range f {
			if r.dest != dest || state[r.at] != 0 {
				continue
			}
			stack = stack[:0]
			cycle := visit(r.at)
			if cycle == nil {
				continue
			}
			var names, lines []string
			last := Pos{}
			for i, at := range cycle {
				names = append(names, s.Nodes[at].Name)
				if i == len(cycle)-1 {
					break
				}
				hop := f[hops[edge{at, dest}]]
				p := hop.from[slices.Index(hop.next, cycle[i+1])].Pos
				if line := strconv.Itoa(p.Line); !slices.Contains(lines, line) {
					lines = append(lines, line)
				}
				if p.Line > last.Line {
					last = p
				}
			}
			errs = append(errs, &Error{File: s.File, Pos: last, Msg: fmt.Sprintf(
				"the paths on lines %s make a forwarding loop toward %s: %s",
				strings.Join(lines, " and "), s.Nodes[dest].Name, strings.Join(names, " → "))})
			break
		}
	}
	return errors.Join(errs...)
}

// checkSources: a relay drops a relayed packet whose source it doesn't know
// (path.Node's forward), so every relay that a path's packets can reach,
// through any next hops, must have a route to the end they come from. A link to
// it isn't enough: the relay knows of one only once it has connected.
func (f forwarding) checkSources(s *Spec) error {
	for _, path := range s.Paths {
		back := slices.Clone(path.Nodes)
		slices.Reverse(back)
		for _, nodes := range [][]int{path.Nodes, back} {
			src, dest := nodes[0], nodes[len(nodes)-1]
			reached := slices.Clone(nodes[1 : len(nodes)-1])
			for i := 0; i < len(reached); i++ {
				r := f[f.find(reached[i], dest)]
				for k, next := range r.next {
					// The first relay never sends a packet back to its source.
					if next == dest || i == 0 && next == src || slices.Contains(reached, next) {
						continue
					}
					if f.find(next, src) < 0 {
						return cutOff(s, path, r.from[k], r.at, next, src, dest)
					}
					reached = append(reached, next)
				}
			}
		}
	}
	return nil
}

func cutOff(s *Spec, a, b Path, at, next, src, dest int) error {
	if a.Pos.Line > b.Pos.Line {
		a, b = b, a
	}
	names := func(nodes ...int) string {
		var out []string
		for _, n := range nodes {
			out = append(out, s.Nodes[n].Name)
		}
		return strings.Join(out, " → ")
	}
	return &Error{File: s.File, Pos: b.Pos, Msg: fmt.Sprintf(
		"the paths on lines %d and %d can't work side by side (%s; %s): %s sends everything for %s to one next server at a time, and %s drops what comes from %s; give both paths the same list of servers between the server they share and %[6]s",
		a.Pos.Line, b.Pos.Line, names(a.Nodes...), names(b.Nodes...), names(at), names(dest), names(next), names(src))}
}

func uniqueDests(f forwarding) []int {
	var dests []int
	for _, r := range f {
		if !slices.Contains(dests, r.dest) {
			dests = append(dests, r.dest)
		}
	}
	return dests
}

func assign(s *Spec, network netip.Prefix, fixed func(Node) netip.Addr) ([]netip.Addr, error) {
	taken := map[netip.Addr]bool{network.Addr(): true}
	for _, n := range s.Nodes {
		if a := fixed(n); a.IsValid() {
			taken[a] = true
		}
	}
	out := make([]netip.Addr, len(s.Nodes))
	next := network.Addr()
	for i, n := range s.Nodes {
		if a := fixed(n); a.IsValid() {
			out[i] = a
			continue
		}
		for taken[next] {
			next = next.Next()
		}
		if !network.Contains(next) {
			return nil, &Error{File: s.File, Pos: n.Pos, Msg: fmt.Sprintf("%s: no address left in %v", n.Name, network)}
		}
		out[i] = next
		taken[next] = true
	}
	return out, nil
}

// checkWithTransports checks what Plan made the way a node's engine will.
func checkWithTransports(sec netmap.Section) error {
	for _, l := range sec.Links {
		for _, e := range l.Endpoints {
			cfg := transport.DialConfig{Credential: e.Credential, Settings: e.Settings}
			if err := transports[e.Transport].t.CheckEndpoint(e.Address.String(), cfg); err != nil {
				return err
			}
		}
	}
	for _, in := range sec.Inbound {
		if err := transports[in.Transport].t.CheckInbound(transport.PeerLink{Verifier: in.Credential, Settings: in.Settings}); err != nil {
			return err
		}
	}
	return nil
}

// NextVersion is the current Unix time, or one past previous if that is as high,
// so nodes always take the new map. Another space's previous doesn't count.
func NextVersion(now time.Time, previous []byte, trust netmap.Trust) uint64 {
	v := uint64(max(now.Unix(), 1))
	if m, err := netmap.Verify(previous, trust); err == nil && m.Header().Version >= v {
		v = m.Header().Version + 1
	}
	return v
}

// Secrets makes a link's secret; from and to are node names.
type Secrets func(from, to, transport string, size int) ([]byte, error)

func RandomSecrets(r io.Reader) Secrets {
	r = orCryptoRand(r)
	return func(_, _, _ string, size int) ([]byte, error) {
		b := make([]byte, size)
		_, err := io.ReadFull(r, b)
		return b, err
	}
}

var ErrNotLab = errors.New("an insecure secrets seed is for lab specs only (lab: true): the seed gives away every link")

// InsecureSeededSecrets gives a link the same secret in every build of one space
// whatever else changed, so a lab test can hand some nodes a newer map and keep
// others on an older one. The seed gives away every link, so only lab specs may
// use it.
func InsecureSeededSecrets(s *Spec, seed string) (Secrets, error) {
	if !s.Lab {
		return nil, fmt.Errorf("%s: %w", s.File, ErrNotLab)
	}
	return func(from, to, transport string, size int) ([]byte, error) {
		var out []byte
		for block := byte(0); len(out) < size; block++ {
			m := hmac.New(sha256.New, []byte(seed))
			m.Write([]byte("thinkpol dev map link secret\x00" + from + "\x00" + to + "\x00" + transport + "\x00"))
			m.Write([]byte{block})
			out = m.Sum(out)
		}
		return out[:size], nil
	}, nil
}

func Build(s *Spec, k Keys, version uint64, secrets Secrets) ([]byte, error) {
	c, _, err := Plan(s, k, version, secrets)
	if err != nil {
		return nil, err
	}
	env, err := netmap.Build(k.Signing, c)
	if errors.Is(err, netmap.ErrInvalidContents) {
		// Plan checks what a spec can get wrong; this is the builder's
		// policy catching something it missed.
		return nil, fmt.Errorf("%s: %w (recipients are the nodes in spec order)", s.File, err)
	}
	return env, err
}

func Rotate(s *Spec, k Keys, path string) (version uint64, nbytes int, err error) {
	previous, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w; a rotation replaces a deployed map, the first build is dev map build", path, err)
	}
	if _, err := netmap.Verify(previous, k.Trust()); err != nil {
		return 0, 0, fmt.Errorf("%s is not a valid map of space %v: %w", path, k.Space, err)
	}
	version = NextVersion(time.Now(), previous, k.Trust())
	env, err := Build(s, k, version, nil)
	if err != nil {
		return 0, 0, err
	}
	if err := WriteMap(path, env); err != nil {
		return 0, 0, err
	}
	return version, len(env), nil
}

// ReadLists reads the spec's list files and sets their references.
func ReadLists(s *Spec, read func(path string) ([]byte, error)) error {
	var errs []error
	fail := func(l List, format string, args ...any) {
		errs = append(errs, &Error{File: s.File, Pos: l.Pos, Msg: "list " + l.Name + ": " + fmt.Sprintf(format, args...)})
	}
	bySum := map[[32]byte]string{}
	var total int
	for i, l := range s.Lists {
		path := l.File
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(s.File), path)
		}
		data, err := read(path)
		if err != nil {
			fail(l, "%v", err)
			continue
		}
		if len(data) > blobs.MaxBlobSize {
			fail(l, "%s is %d bytes, more than a node holds (%d)", path, len(data), blobs.MaxBlobSize)
			continue
		}
		// The header lists every list, and servers hold all of them.
		if total += len(data); total > blobs.ServerMaxHeldSize {
			fail(l, "the lists together pass %d bytes, what a server holds", blobs.ServerMaxHeldSize)
			continue
		}
		if _, err := lists.Decode(data); err != nil {
			fail(l, "%s is not a GeoIP list blob (`thinkpol dev lists build` writes them): %v", path, err)
			continue
		}
		ref := netmap.BlobRef{Kind: netmap.BlobGeoIP, SHA256: sha256.Sum256(data), Size: uint64(len(data)), Name: l.Name}
		if other, dup := bySum[ref.SHA256]; dup {
			fail(l, "same content as list %s", other)
			continue
		}
		bySum[ref.SHA256] = l.Name
		s.Lists[i].Ref = ref
	}
	return errors.Join(errs...)
}
