package dns

import (
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"
)

// Overlay names change only with the map.
const overlayTTL = 30

// The DNS flag day's EDNS buffer size.
const upstreamUDPSize = 1232

func (s *Server) serveDNS(w dns.ResponseWriter, req *dns.Msg) {
	s.n.queries.Add(1)
	src := addrOf(w.RemoteAddr())
	cfg := s.cfg.Load()
	resp := s.answer(cfg, src, req)
	// A rule by name that has come meanwhile, or the real address could go another way.
	for s.opts.Sites != nil && s.cfg.Load() != cfg {
		cfg = s.cfg.Load()
		resp = s.answer(cfg, src, req)
	}
	_, udp := w.LocalAddr().(*net.UDPAddr)
	fit(resp, req, udp)
	_ = w.WriteMsg(resp)
}

func addrOf(a net.Addr) netip.Addr {
	switch a := a.(type) {
	case *net.UDPAddr:
		return a.AddrPort().Addr().Unmap()
	case *net.TCPAddr:
		return a.AddrPort().Addr().Unmap()
	}
	return netip.Addr{}
}

func (s *Server) answer(cfg *Config, src netip.Addr, req *dns.Msg) *dns.Msg {
	if m := s.refuse(cfg, src, req); m != nil {
		return m
	}
	labels := dns.SplitDomainName(strings.ToLower(req.Question[0].Name))
	name := strings.Join(labels, ".")
	route, m := s.routeOrAnswer(cfg, req, labels, name)
	if m != nil {
		return m
	}
	ups, ok := s.pickUpstreams(route)
	if !ok {
		return reply(req, dns.RcodeServerFailure)
	}
	m = s.forward(req, src, name, route, ups)
	if s.opts.Sites == nil {
		return m
	}
	if route.ByName {
		m = s.siteAnswer(cfg, req, m, name)
	}
	// The OS must ask again for each connection: by an answer that it keeps, the site would
	// go on as before when the rules have changed. The resolver's own cache has the rest.
	for _, rr := range slices.Concat(m.Answer, m.Ns) {
		rr.Header().Ttl = 0
	}
	return m
}

// refuse returns nil for a query the resolver takes.
func (s *Server) refuse(cfg *Config, src netip.Addr, req *dns.Msg) *dns.Msg {
	if !slices.ContainsFunc(cfg.Clients, func(p netip.Prefix) bool { return p.Contains(src) }) {
		s.n.refused.Add(1)
		return reply(req, dns.RcodeRefused)
	}
	if req.Response || req.Opcode != dns.OpcodeQuery || len(req.Question) != 1 {
		s.n.refused.Add(1)
		return reply(req, dns.RcodeNotImplemented)
	}
	// A label with an escaped dot (or anything escaped) would match the
	// rules as a different name than the one asked: refused.
	if strings.ContainsRune(req.Question[0].Name, '\\') {
		s.n.refused.Add(1)
		return reply(req, dns.RcodeRefused)
	}
	return nil
}

// routeOrAnswer returns a message for a name it answers here.
func (s *Server) routeOrAnswer(cfg *Config, req *dns.Msg, labels []string, name string) (Route, *dns.Msg) {
	// Anything with an `internal` label is the overlay's or a search-list
	// retry of an overlay name: never forwarded.
	if slices.Contains(labels, "internal") {
		s.n.overlay.Add(1)
		if labels[len(labels)-1] != "internal" {
			return Route{}, nameError(req)
		}
		return Route{}, overlayAnswer(cfg, req, name, req.Question[0].Qtype)
	}
	// resolver.arpa is the resolver's own name (RFC 9462): an answer for
	// _dns.resolver.arpa would have the OS upgrade it to an encrypted
	// resolver (DDR) that bypasses the node. There is none.
	if n := len(labels); n >= 2 && labels[n-1] == "arpa" && labels[n-2] == "resolver" {
		s.n.blocked.Add(1)
		return Route{}, nameError(req)
	}
	// Firefox asks for it, and leaves its own encrypted lookups off if there is none: by them
	// no rule for a name would hold.
	if name == "use-application-dns.net" && s.opts.Sites != nil {
		s.n.blocked.Add(1)
		return Route{}, nameError(req)
	}
	if p, full, ok := reversePrefix(labels); ok {
		return s.reverseRoute(cfg, req, p, full)
	}
	if cfg.Route != nil {
		return cfg.Route(name), nil
	}
	return Route{Kind: RouteDirect}, nil
}

// full: p is a whole address, not a zone.
func (s *Server) reverseRoute(cfg *Config, req *dns.Msg, p netip.Prefix, full bool) (Route, *dns.Msg) {
	switch {
	case slices.ContainsFunc(cfg.Overlay, p.Overlaps):
		s.n.overlay.Add(1)
		if !full {
			return Route{}, nameError(req)
		}
		return Route{}, reverseAnswer(cfg, req, p.Addr(), req.Question[0].Qtype)
	case cfg.RouteAddr == nil:
		return Route{Kind: RouteDirect}, nil
	case full:
		return cfg.RouteAddr(p.Addr()), nil
	}
	return Route{Kind: RouteBlock}, nil // a reverse zone, not an address: no rule says where
}

type upstreamSet struct {
	servers []netip.AddrPort
	dial    dialFunc
	timeout time.Duration // of one server
	// direct is the list servers is from, nil for an exit node.
	direct *[]netip.AddrPort
}

// pickUpstreams returns false for a route that blocks the query.
func (s *Server) pickUpstreams(route Route) (upstreamSet, bool) {
	switch route.Kind {
	case RouteDirect:
		s.n.direct.Add(1)
		direct := s.upstreams.Load()
		return upstreamSet{servers: *direct, dial: dialWith(s.opts.Control), timeout: upstreamTimeout, direct: direct}, true
	case RouteTunnel:
		s.n.tunnel.Add(1)
		servers := []netip.AddrPort{netip.AddrPortFrom(route.Via, s.opts.TunnelPort)}
		return upstreamSet{servers: servers, dial: s.opts.Net.Dial, timeout: exitTimeout}, true
	}
	s.n.blocked.Add(1)
	return upstreamSet{}, false
}

func (s *Server) forward(req *dns.Msg, src netip.Addr, name string, route Route, ups upstreamSet) *dns.Msg {
	q := req.Question[0]
	do := false
	if opt := req.IsEdns0(); opt != nil {
		do = opt.Do()
	}
	key := cacheKey{name: name, qtype: q.Qtype, qclass: q.Qclass, do: do, cd: req.CheckingDisabled, route: routeKey(route)}
	if m, ok := s.cache.get(key, time.Now()); ok {
		s.n.cacheHits.Add(1)
		return m
	}

	if !s.takeClient(src) {
		s.n.failed.Add(1)
		return reply(req, dns.RcodeServerFailure)
	}
	defer s.releaseClient(src)
	select {
	case s.inflight <- struct{}{}:
		defer func() { <-s.inflight }()
	default:
		s.n.failed.Add(1)
		return reply(req, dns.RcodeServerFailure)
	}
	out := new(dns.Msg)
	out.RecursionDesired = true
	out.CheckingDisabled = req.CheckingDisabled
	out.Question = []dns.Question{{Name: dns.Fqdn(name), Qtype: q.Qtype, Qclass: q.Qclass}}
	// Only our own EDNS record: none of the client's options (its subnet,
	// cookies) travel upstream.
	out.SetEdns0(upstreamUDPSize, do)
	resp := s.askInOrder(out, ups)
	failed := resp == nil || resp.Rcode == dns.RcodeServerFailure
	if len(ups.servers) > 0 {
		// An exit node says SERVFAIL when its own upstreams are silent.
		s.recent.add(time.Now(), !failed || resp != nil && ups.direct != nil)
	}
	if failed {
		s.n.failed.Add(1)
		return reply(req, dns.RcodeServerFailure)
	}
	s.cache.put(key, resp, time.Now())
	return resp
}

// askInOrder returns nil if no server answered.
func (s *Server) askInOrder(m *dns.Msg, ups upstreamSet) *dns.Msg {
	var last *dns.Msg
	var silent []netip.AddrPort
	for _, srv := range ups.servers {
		r, err := s.exchange(s.ctx, m, srv, ups.dial, ups.timeout)
		if err != nil {
			silent = append(silent, srv)
			continue
		}
		if r.Rcode == dns.RcodeServerFailure || r.Rcode == dns.RcodeRefused {
			last = r
			continue
		}
		if ups.direct != nil && len(silent) > 0 {
			s.askLast(ups.direct, silent)
		}
		return r
	}
	if last != nil {
		last = last.Copy()
		last.Rcode = dns.RcodeServerFailure
	}
	return last
}

// askLast moves the silent ones of list behind the others, unless another
// query or SetUpstreams changed the upstreams meanwhile.
func (s *Server) askLast(list *[]netip.AddrPort, silent []netip.AddrPort) {
	order := slices.DeleteFunc(slices.Clone(*list), func(a netip.AddrPort) bool { return slices.Contains(silent, a) })
	order = append(order, silent...)
	if s.upstreams.CompareAndSwap(list, &order) && order[0] != (*list)[0] {
		s.opts.Log.Info("DNS: the first upstream is silent, another one is asked first now", "silent", (*list)[0], "first", order[0])
	}
}

func reply(req *dns.Msg, rcode int) *dns.Msg {
	m := new(dns.Msg)
	m.SetRcode(req, rcode)
	m.RecursionAvailable = true
	return m
}

// For names the resolver answers for itself.
func nameError(req *dns.Msg) *dns.Msg {
	m := reply(req, dns.RcodeNameError)
	m.Authoritative = true
	return m
}

func fit(resp, req *dns.Msg, udp bool) {
	resp.Id = req.Id
	resp.Compress = true
	resp.Response = true
	resp.RecursionDesired = req.RecursionDesired
	resp.Question = req.Question
	reqOpt := req.IsEdns0()
	resp.Extra = slices.DeleteFunc(resp.Extra, func(rr dns.RR) bool { return rr.Header().Rrtype == dns.TypeOPT })
	if reqOpt != nil {
		opt := new(dns.OPT)
		opt.Hdr.Name, opt.Hdr.Rrtype = ".", dns.TypeOPT
		opt.SetUDPSize(upstreamUDPSize)
		opt.SetDo(reqOpt.Do())
		resp.Extra = append(resp.Extra, opt)
	}
	if !udp {
		return
	}
	size := dns.MinMsgSize
	if reqOpt != nil {
		size = max(dns.MinMsgSize, min(int(reqOpt.UDPSize()), upstreamUDPSize))
	}
	resp.Truncate(size)
}

func overlayAnswer(cfg *Config, req *dns.Msg, name string, qtype uint16) *dns.Msg {
	m := reply(req, dns.RcodeSuccess)
	m.Authoritative = true
	var addrs []netip.Addr
	known := false
	for _, zone := range cfg.Zones {
		if name == zone {
			return m
		}
		if label, ok := strings.CutSuffix(name, "."+zone); ok {
			addrs, known = cfg.Names[label]
		}
	}
	if !known {
		m.Rcode = dns.RcodeNameError
		return m
	}
	for _, a := range addrs {
		hdr := dns.RR_Header{Name: req.Question[0].Name, Class: dns.ClassINET, Ttl: overlayTTL}
		switch {
		case a.Is4() && (qtype == dns.TypeA || qtype == dns.TypeANY):
			hdr.Rrtype = dns.TypeA
			m.Answer = append(m.Answer, &dns.A{Hdr: hdr, A: a.AsSlice()})
		case a.Is6() && (qtype == dns.TypeAAAA || qtype == dns.TypeANY):
			hdr.Rrtype = dns.TypeAAAA
			m.Answer = append(m.Answer, &dns.AAAA{Hdr: hdr, AAAA: a.AsSlice()})
		}
	}
	return m
}

func reverseAnswer(cfg *Config, req *dns.Msg, a netip.Addr, qtype uint16) *dns.Msg {
	m := reply(req, dns.RcodeNameError)
	m.Authoritative = true
	if len(cfg.Zones) == 0 {
		return m
	}
	for label, addrs := range cfg.Names {
		if !slices.Contains(addrs, a) {
			continue
		}
		m.Rcode = dns.RcodeSuccess
		if qtype == dns.TypePTR || qtype == dns.TypeANY {
			hdr := dns.RR_Header{Name: req.Question[0].Name, Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: overlayTTL}
			m.Answer = append(m.Answer, &dns.PTR{Hdr: hdr, Ptr: dns.Fqdn(label + "." + cfg.Zones[0])})
		}
		break
	}
	return m
}

// full: the name stands for a whole address, not a zone. labels must be
// lowercase.
func reversePrefix(labels []string) (p netip.Prefix, full, ok bool) {
	n := len(labels)
	switch {
	case n >= 2 && labels[n-1] == "arpa" && labels[n-2] == "in-addr":
		octets := labels[:n-2]
		if len(octets) > 4 {
			return p, false, false
		}
		var b [4]byte
		for i, o := range octets {
			v, err := strconv.ParseUint(o, 10, 8)
			if err != nil || len(o) > 1 && o[0] == '0' {
				return p, false, false
			}
			b[len(octets)-1-i] = byte(v)
		}
		return netip.PrefixFrom(netip.AddrFrom4(b), 8*len(octets)), len(octets) == 4, true
	case n >= 2 && labels[n-1] == "arpa" && labels[n-2] == "ip6":
		nibbles := labels[:n-2]
		if len(nibbles) > 32 {
			return p, false, false
		}
		var b [16]byte
		for i, nb := range nibbles {
			v, err := strconv.ParseUint(nb, 16, 4)
			if err != nil || len(nb) != 1 {
				return p, false, false
			}
			j := len(nibbles) - 1 - i
			b[j/2] |= byte(v) << (4 * (1 - j%2))
		}
		return netip.PrefixFrom(netip.AddrFrom16(b), 4*len(nibbles)), len(nibbles) == 32, true
	}
	return p, false, false
}

func routeKey(r Route) string {
	if r.Kind != RouteTunnel {
		return strconv.Itoa(int(r.Kind))
	}
	return "t " + r.Via.String()
}
