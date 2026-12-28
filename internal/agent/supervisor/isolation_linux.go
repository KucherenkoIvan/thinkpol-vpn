//go:build linux && !android

package supervisor

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"github.com/mdlayher/netlink"
	"golang.org/x/sys/unix"
)

// The root namespace is the only place the spaces' veths meet, so it is
// where they are kept apart: a worker owns its veth, so the separation can't
// rely on the spaces' routes or on the kernel trusting a space's packets. The
// supervisor's tables, rebuilt from all slots in one atomic flush:
//
//	table inet thinkpol-supervisor {
//	  chain antispoof { hook prerouting priority raw - 10;
//	    per slot: iifname tp-spaceN, source not the slot's transit address: drop }
//	  chain ct_pre { hook prerouting priority raw;
//	    per slot: iifname tp-spaceN daddr <the root end's transit address> ct zone set N+1
//	              iifname tp-spaceN meta pkttype != host ct zone set N+1 }
//	  chain ct_out { hook output priority raw; per slot: oifname tp-spaceN ct zone set N+1 }
//	  chain forward { hook forward priority filter;
//	    iifname tp-space* ct state invalid,untracked drop
//	    with Options.EgressInterface: iifname tp-space* oifname <exit>
//	      tcp flags syn tcp option maxseg size set rt mtu
//	    per slot: iifname != tp-space* oifname tp-spaceN ct state established,related
//	              ct original saddr <the slot's transit address> accept
//	    oifname tp-space* drop
//	    iifname tp-space* goto space_out
//	    per family whose forwarding the supervisor turned on:
//	      iifname != tp-space* oifname != tp-space* meta nfproto <family> drop }
//	  chain space_out {
//	    per slot: iifname tp-spaceN ct state new ct count over <MaxFlowsPerSpace> drop
//	    per slot and learned address (grants): iifname tp-spaceN oifname <uplink> daddr A
//	              meta l4proto udp th sport <the worker's> th dport P
//	              ct original saddr <the slot's transit address> accept
//	      and drop, whatever the interface
//	    daddr in EgressAllowed goto space_accept
//	    daddr in egressBlocked or a transit range drop
//	    goto space_accept }
//	  chain space_accept {
//	    per slot and family with egress: iifname tp-spaceN oifname <exit> meta nfproto <family>
//	              ct original saddr <the slot's transit address> accept
//	    per slot and dial: iifname tp-spaceN oifname <uplink or exit> daddr A meta l4proto <proto> th dport P
//	              ct original saddr <the slot's transit address> accept
//	    drop }
//	  chain input { hook input priority filter;
//	    per slot: iifname tp-spaceN ct state established ct original daddr <the slot's transit address> accept
//	    iifname tp-space* drop }
//	  with Options.EgressInterface (addExitGuard):
//	    forward: oifname != tp-space* daddr in <a transit range> drop
//	    input: iifname <exit> ct state new,invalid,untracked l4proto != icmp, ipv6-icmp
//	           th dport in MasqueradePorts drop
//	    chain output { hook output priority filter;
//	      oifname != tp-space* oifname != <exit> ct original saddr in <a transit range> drop }
//	  chain gate { as in container mode }
//	  chain postrouting { type nat hook postrouting priority srcnat;
//	    oifname != tp-space* saddr in <a transit range> masquerade to :MasqueradePorts }
//	  chain postrouting_guard { hook postrouting priority srcnat + 10;
//	    oifname != tp-space* saddr in <a transit range> drop }
//	}
//	table arp thinkpol-supervisor-arp {
//	  chain input { hook input priority filter; iifname tp-space* drop }
//	}
//
// <exit> is what the members leave by, and the dials that must
// (Dial.ByEgressInterface), <uplink> what the spaces' other dials do: the same
// interface without Options.EgressInterface. With it, the routes that bring each
// packet to its own are routeExit's, and these accepts hold whatever the routes say.
// The maxseg rule keeps the segments a site sends within the egress interface's MTU, which is
// often below the site's own; what a member sends is cut by the ICMP errors the root
// namespace answers it.
//
// Every accept is bound to the slot that owns the conntrack entry, by its
// original-direction address: conntrack takes an ICMP error as "related" to
// whichever flow its inner header quotes, so a space can forge one that gets
// another space's or the root's entry. The input chain takes no "related" at
// all, so such an error never reaches the root's sockets or its route cache.
//
// Conntrack zones are belt and braces. What a space sends on (egress, its
// dials) stays in zone 0: replies arrive by the uplink before anything could
// tell their zone, and must find their flow to be un-NATed. (nftables can set a
// zone for the original direction only, but google/nftables can't express it,
// and "fib daddr type" isn't in every kernel.)
//
// Permanent neighbour entries on both veth ends (see wire) make ARP and ND
// unnecessary: the arp table drops a space's ARP, and anti-spoof its ND (whose
// sources are link-local), so neither floods the root's neighbour table.

// connlimitOver is NFT_CONNLIMIT_F_INV: the connlimit expression matches
// above its count. ctDirOriginal is IP_CT_DIR_ORIGINAL.
const (
	connlimitOver = 1
	ctDirOriginal = 0
)

// The arp family numbers its hooks apart from inet's: NF_ARP_IN is 0 and
// NF_ARP_OUT is 1, which is NF_INET_LOCAL_IN, so nftables.ChainHookInput on an
// arp chain attaches it to output, where no packet has an input interface.
var (
	arpHookIn  = nftables.ChainHookRef(0)
	arpHookOut = nftables.ChainHookRef(1)
)

// slotZone is nonzero, so what a space exchanges with the root namespace itself never
// shares conntrack with the root's own flows (zone 0).
func slotZone(slot int) uint16 { return uint16(slot + 1) }

type slotRule struct {
	link string
	src  [2]netip.Addr
	gw   [2]netip.Addr // the root end's transit addresses
	zone uint16
	// egress are the families granted and carried by the exit.
	egress [2]bool
	dials  []Dial
	// learned are the p2p links' (grants).
	learned []Dial
}

type tableState struct {
	rules []slotRule
	// uplink and exit are waysOut's; empty: no dials, no egress.
	// egressInterface is Options.EgressInterface.
	uplink, exit, egressInterface string
	// owned are the families whose forwarding the supervisor turned on.
	owned [2]bool
	// maxFlows caps each space's flows through the root; 0: no cap.
	maxFlows           int
	egressAllowed      []netip.Prefix
	transit4, transit6 netip.Prefix
	gate               gateReach
	// unbound and arpOnOutput are negative controls of tests (Options).
	unbound     bool
	arpOnOutput bool
}

// tableState snapshots what the tables need; the caller holds s.mu.
func (s *Supervisor) tableState() tableState {
	st := tableState{
		uplink: s.uplink.Name, exit: s.exit.Name, egressInterface: s.opts.EgressInterface,
		owned: s.forwarding.owned(), maxFlows: s.maxFlows,
		egressAllowed: s.opts.EgressAllowed,
		transit4:      s.opts.TransitIPv4, transit6: s.opts.TransitIPv6,
		gate: s.gateReach, unbound: s.opts.unboundAccepts, arpOnOutput: s.opts.arpOnOutput,
	}
	for _, w := range s.workers {
		grant, dials := w.egressRules()
		st.rules = append(st.rules, slotRule{
			link:    w.link,
			src:     [2]netip.Addr{w.transit.space[0].Addr(), w.transit.space[1].Addr()},
			gw:      [2]netip.Addr{w.transit.root[0].Addr(), w.transit.root[1].Addr()},
			zone:    slotZone(w.slot),
			egress:  s.effective(grant),
			dials:   dials,
			learned: w.learned(),
		})
	}
	return st
}

// effective: the caller holds s.mu.
func (s *Supervisor) effective(grant EgressGrant) [2]bool {
	return [2]bool{grant.IPv4 && s.exit.IPv4, grant.IPv6 && s.exit.IPv6}
}

func (s *Supervisor) applyIsolation(st tableState) error {
	if f := s.opts.failIsolation; f != nil {
		if err := f.fail(len(st.rules)); err != nil {
			return err
		}
	}
	return buildIsolation(st)
}

func (s *Supervisor) installIsolation() error {
	s.mu.Lock()
	st := s.tableState()
	s.mu.Unlock()
	return s.applyIsolation(st)
}

// buildIsolation is a plain function of the state, so a test builds and inspects the
// tables without a supervisor.
func buildIsolation(st tableState) error {
	// The kernel answers each rule, and all of them before any answer is read: the
	// default buffer ends at about 8 spaces.
	c, err := nftables.New(nftables.WithSockOptions(func(c *netlink.Conn) error { return c.SetReadBuffer(8 << 20) }))
	if err != nil {
		return fmt.Errorf("nftables: %w", err)
	}
	r := newRules(c, st)
	r.addAntiSpoof(st)
	r.addZones(st)
	r.addForward(st)
	r.addSpaceOut(st)
	r.addSpaceAccept(st)
	r.addInput(st)
	r.addMasquerade(st)
	if st.egressInterface != "" {
		r.addExitGuard(st)
	}
	r.addArp()
	addGate(c, r.inet, st.gate)
	if err := c.Flush(); err != nil {
		return fmt.Errorf("nftables: apply isolation (%d slots): %w", len(st.rules), err)
	}
	return nil
}

type rules struct {
	c         *nftables.Conn
	inet, arp *nftables.Table

	antiSpoof, ctPre, ctOut, forward, spaceOut, spaceAccept, input, nat, guard, arpChain *nftables.Chain
}

// newRules replaces the tables atomically: add, delete, add, so the delete holds
// whether or not they were there.
func newRules(c *nftables.Conn, st tableState) *rules {
	r := &rules{
		c:    c,
		inet: &nftables.Table{Family: nftables.TableFamilyINet, Name: TableName},
		arp:  &nftables.Table{Family: nftables.TableFamilyARP, Name: ArpTableName},
	}
	for _, t := range []*nftables.Table{r.inet, r.arp} {
		c.AddTable(t)
		c.DelTable(t)
		c.AddTable(t)
	}
	accept := nftables.ChainPolicyAccept
	filter := nftables.ChainTypeFilter
	base := func(table *nftables.Table, name string, typ nftables.ChainType, hook *nftables.ChainHook, prio nftables.ChainPriority) *nftables.Chain {
		return c.AddChain(&nftables.Chain{
			Name: name, Table: table, Type: typ,
			Hooknum: hook, Priority: nftables.ChainPriorityRef(prio), Policy: &accept,
		})
	}
	regular := func(name string) *nftables.Chain { return c.AddChain(&nftables.Chain{Name: name, Table: r.inet}) }
	r.antiSpoof = base(r.inet, "antispoof", filter, nftables.ChainHookPrerouting, *nftables.ChainPriorityRaw-10)
	r.ctPre = base(r.inet, "ct_pre", filter, nftables.ChainHookPrerouting, *nftables.ChainPriorityRaw)
	r.ctOut = base(r.inet, "ct_out", filter, nftables.ChainHookOutput, *nftables.ChainPriorityRaw)
	r.forward = base(r.inet, "forward", filter, nftables.ChainHookForward, *nftables.ChainPriorityFilter)
	r.spaceOut, r.spaceAccept = regular("space_out"), regular("space_accept")
	r.input = base(r.inet, "input", filter, nftables.ChainHookInput, *nftables.ChainPriorityFilter)
	r.nat = base(r.inet, "postrouting", nftables.ChainTypeNAT, nftables.ChainHookPostrouting, *nftables.ChainPriorityNATSource)
	r.guard = base(r.inet, "postrouting_guard", filter, nftables.ChainHookPostrouting, *nftables.ChainPriorityNATSource+10)
	arpHook := arpHookIn
	if st.arpOnOutput {
		arpHook = arpHookOut
	}
	r.arpChain = base(r.arp, "input", filter, arpHook, *nftables.ChainPriorityFilter)
	return r
}

func (r *rules) add(chain *nftables.Chain, exprs ...expr.Any) {
	r.c.AddRule(&nftables.Rule{Table: chain.Table, Chain: chain, Exprs: exprs})
}

// addAntiSpoof runs before conntrack sees a packet.
func (r *rules) addAntiSpoof(st tableState) {
	for _, sr := range st.rules {
		for _, a := range sr.src {
			r.add(r.antiSpoof, antiSpoof(sr.link, a)...)
		}
	}
}

// addZones puts what is the root namespace's own business (a space's exchange with
// its end of the veth pair, its broadcasts, what the root namespace sends it) in the
// slot's own conntrack zone.
func (r *rules) addZones(st tableState) {
	for _, sr := range st.rules {
		for _, gw := range sr.gw {
			r.add(r.ctPre, all(linkExact(expr.MetaKeyIIFNAME, sr.link), daddrIn(netip.PrefixFrom(gw, gw.BitLen())), zone(sr.zone))...)
		}
		r.add(r.ctPre, all(linkExact(expr.MetaKeyIIFNAME, sr.link), notHost(), zone(sr.zone))...)
		r.add(r.ctOut, all(linkExact(expr.MetaKeyOIFNAME, sr.link), zone(sr.zone))...)
	}
}

// addForward confines forwarding to the spaces' traffic only where the supervisor
// turned it on: forwarding that was on already isn't its to confine.
func (r *rules) addForward(st tableState) {
	r.add(r.forward, drop(all(spaceLink(expr.MetaKeyIIFNAME), ctState(expr.CtStateBitINVALID|expr.CtStateBitUNTRACKED)))...)
	for _, sr := range st.rules {
		for _, a := range sr.src {
			r.add(r.forward, all(spaceLinkNot(expr.MetaKeyIIFNAME), linkExact(expr.MetaKeyOIFNAME, sr.link),
				ctState(expr.CtStateBitESTABLISHED|expr.CtStateBitRELATED), ctOriginal(st.unbound, expr.CtKeySRC, a), accept())...)
		}
	}
	r.add(r.forward, drop(spaceLink(expr.MetaKeyOIFNAME))...)
	if st.egressInterface != "" && st.exit != "" {
		r.add(r.forward, all(spaceLink(expr.MetaKeyIIFNAME), linkExact(expr.MetaKeyOIFNAME, st.exit), clampMSS())...)
	}
	r.add(r.forward, all(spaceLink(expr.MetaKeyIIFNAME), jump(r.spaceOut))...)
	for i, nfproto := range []byte{unix.NFPROTO_IPV4, unix.NFPROTO_IPV6} {
		if st.owned[i] {
			r.add(r.forward, drop(all(spaceLinkNot(expr.MetaKeyIIFNAME), spaceLinkNot(expr.MetaKeyOIFNAME), nfprotoIs(nfproto)))...)
		}
	}
}

func (r *rules) addSpaceOut(st tableState) {
	if st.maxFlows > 0 {
		for _, sr := range st.rules {
			r.add(r.spaceOut, drop(all(linkExact(expr.MetaKeyIIFNAME, sr.link), ctState(expr.CtStateBitNEW),
				[]expr.Any{&expr.Connlimit{Count: uint32(st.maxFlows), Flags: connlimitOver}}))...)
		}
	}
	for _, sr := range st.rules {
		for _, d := range sr.learned {
			if st.uplink != "" {
				r.add(r.spaceOut, all(linkExact(expr.MetaKeyIIFNAME, sr.link), linkExact(expr.MetaKeyOIFNAME, st.uplink),
					dialMatch(d), ctOriginal(st.unbound, expr.CtKeySRC, sr.src[0]), accept())...)
			}
			// Nor by the egress interface, which space_accept has.
			r.add(r.spaceOut, drop(all(linkExact(expr.MetaKeyIIFNAME, sr.link), dialMatch(d)))...)
		}
	}
	addRefusals(r.add, r.spaceOut, r.spaceAccept, st.egressAllowed, slices.Concat(egressBlocked, []netip.Prefix{st.transit4, st.transit6}))
}

// addRefusals ends a refusal chain. allowed comes first: it is what blocked must let
// through.
func addRefusals(add func(*nftables.Chain, ...expr.Any), out, accepting *nftables.Chain, allowed, blocked []netip.Prefix) {
	for _, p := range allowed {
		add(out, all(daddrIn(p), jump(accepting))...)
	}
	for _, p := range blocked {
		add(out, drop(daddrIn(p))...)
	}
	add(out, jump(accepting)...)
}

// wayOut is the interface d leaves by, of the two waysOut has.
func (d Dial) wayOut(uplink, exit string) string {
	if d.ByEgressInterface {
		return exit
	}
	return uplink
}

func (r *rules) addSpaceAccept(st tableState) {
	for _, sr := range st.rules {
		for i, a := range sr.src {
			if st.exit != "" && sr.egress[i] {
				r.add(r.spaceAccept, all(linkExact(expr.MetaKeyIIFNAME, sr.link), linkExact(expr.MetaKeyOIFNAME, st.exit),
					ctOriginal(st.unbound, expr.CtKeySRC, a), accept())...)
			}
		}
		for _, d := range sr.dials {
			out := d.wayOut(st.uplink, st.exit)
			if out == "" {
				continue
			}
			a := sr.src[0]
			if !d.Address.Addr().Unmap().Is4() {
				a = sr.src[1]
			}
			r.add(r.spaceAccept, all(linkExact(expr.MetaKeyIIFNAME, sr.link), linkExact(expr.MetaKeyOIFNAME, out),
				dialMatch(d), ctOriginal(st.unbound, expr.CtKeySRC, a), accept())...)
		}
	}
	r.add(r.spaceAccept, drop(nil)...)
}

// addInput lets a space reach nothing of the root namespace's own, past
// replies to what the root namespace started with it.
func (r *rules) addInput(st tableState) {
	state := expr.CtStateBitESTABLISHED
	if st.unbound {
		state |= expr.CtStateBitRELATED
	}
	for _, sr := range st.rules {
		for _, a := range sr.src {
			r.add(r.input, all(linkExact(expr.MetaKeyIIFNAME, sr.link), ctState(state),
				ctOriginal(st.unbound, expr.CtKeyDST, a), accept())...)
		}
	}
	r.add(r.input, drop(spaceLink(expr.MetaKeyIIFNAME))...)
}

// addMasquerade also drops any transit source about to leave unmasqueraded.
func (r *rules) addMasquerade(st tableState) {
	for _, p := range []netip.Prefix{st.transit4, st.transit6} {
		r.add(r.nat, masquerade(p)...)
		r.add(r.guard, drop(all(spaceLinkNot(expr.MetaKeyOIFNAME), addrIn(p, srcOffset(p.Addr()))))...)
	}
}

// addExitGuard keeps what a site sends by the egress interface, and the kernel's own
// word on it, from leaving by another: packets of a flow whose space is gone, and ICMP
// errors to the site, which take the main table's route. The name is Options's, so it
// holds with no interface and with no supervisor.
func (r *rules) addExitGuard(st tableState) {
	accept := nftables.ChainPolicyAccept
	output := r.c.AddChain(&nftables.Chain{
		Name: "output", Table: r.inet, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityFilter, Policy: &accept,
	})
	for _, p := range []netip.Prefix{st.transit4, st.transit6} {
		r.add(r.forward, drop(all(spaceLinkNot(expr.MetaKeyOIFNAME), daddrIn(p)))...)
		n := uint32(p.Addr().BitLen() / 8)
		r.add(output, drop(all(spaceLinkNot(expr.MetaKeyOIFNAME), linkNot(expr.MetaKeyOIFNAME, st.egressInterface), family(p.Addr()), []expr.Any{
			&expr.Ct{Register: 1, Key: expr.CtKeySRC, Direction: ctDirOriginal},
			&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: n, Mask: prefixMask(p), Xor: make([]byte, n)},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: p.Masked().Addr().AsSlice()},
		}))...)
	}
	r.add(r.input, drop(strays(st.egressInterface))...)
}

// strays are what comes by link for a masqueraded flow conntrack no longer knows, as
// after the interface was down: the kernel would answer with a reset or a port
// unreachable, by whatever route the interface's address has at that moment.
func strays(link string) []expr.Any {
	return all(linkExact(expr.MetaKeyIIFNAME, link), ctState(expr.CtStateBitNEW|expr.CtStateBitINVALID|expr.CtStateBitUNTRACKED), []expr.Any{
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: []byte{unix.IPPROTO_ICMPV6}},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: []byte{unix.IPPROTO_ICMP}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2},
		&expr.Range{Op: expr.CmpOpEq, Register: 1,
			FromData: binaryutil.BigEndian.PutUint16(MasqueradePorts[0]), ToData: binaryutil.BigEndian.PutUint16(MasqueradePorts[1])},
	})
}

// gateReach is what the gate's user may send but for answers to what came in.
type gateReach struct {
	// sites are what the listeners connect to for whoever comes.
	sites []netip.AddrPort
	// ports are the datagram listeners': conntrack forgets a link that is idle for some
	// minutes, and the next datagram to it is no answer then.
	ports []uint16
}

func (g gateReach) equal(o gateReach) bool {
	return slices.Equal(g.sites, o.sites) && slices.Equal(g.ports, o.ports)
}

// addGate: the connections the gate handed to a worker are its user's too.
func addGate(c *nftables.Conn, table *nftables.Table, reach gateReach) {
	policy := nftables.ChainPolicyAccept
	chain := c.AddChain(&nftables.Chain{
		Name: "gate", Table: table, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityFilter, Policy: &policy,
	})
	add := func(exprs []expr.Any) {
		c.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: append(skuid(GateUID), exprs...)})
	}
	add(all(ctState(expr.CtStateBitESTABLISHED), accept()))
	for _, site := range reach.sites {
		add(all(dialMatch(Dial{Address: site, Network: "tcp"}), accept()))
	}
	for _, port := range reach.ports {
		add(all([]expr.Any{
			&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_UDP}},
			&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 0, Len: 2},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binary.BigEndian.AppendUint16(nil, port)},
		}, accept()))
	}
	add(drop(nil))
}

func (r *rules) addArp() {
	r.add(r.arpChain, drop(spaceLink(expr.MetaKeyIIFNAME))...)
}

// zone is "ct zone set <z>".
func zone(z uint16) []expr.Any {
	return []expr.Any{
		&expr.Immediate{Register: 1, Data: binaryutil.NativeEndian.PutUint16(z)},
		&expr.Ct{Register: 1, SourceRegister: true, Key: expr.CtKeyZONE},
	}
}

// notHost is "meta pkttype != host": broadcast and multicast frames.
func notHost() []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyPKTTYPE, Register: 1},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: []byte{unix.PACKET_HOST}},
	}
}

// ctState is "ct state & bits != 0".
func ctState(bits uint32) []expr.Any {
	return []expr.Any{
		&expr.Ct{Register: 1, Key: expr.CtKeySTATE},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: binaryutil.NativeEndian.PutUint32(bits), Xor: make([]byte, 4)},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: make([]byte, 4)},
	}
}

// ctOriginal is "nfproto == a's family; ct original <saddr|daddr> == a". In the inet
// family the kernel loads the whole 16-byte tuple address; an IPv4 one is its first 4
// bytes. (google/nftables sends the direction as 4 bytes, of which the kernel reads
// the first: 0, the original direction, is all this asks.) unbound: the family only.
func ctOriginal(unbound bool, key expr.CtKey, a netip.Addr) []expr.Any {
	if unbound {
		return family(a)
	}
	return append(family(a),
		&expr.Ct{Register: 1, Key: key, Direction: ctDirOriginal},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: a.AsSlice()},
	)
}

// antiSpoof is "iifname == link; nfproto == addr's family; source != addr;
// drop".
func antiSpoof(link string, addr netip.Addr) []expr.Any {
	return append(linkExact(expr.MetaKeyIIFNAME, link), append(family(addr),
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: srcOffset(addr), Len: uint32(addr.BitLen() / 8)},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: addr.AsSlice()},
		&expr.Counter{},
		&expr.Verdict{Kind: expr.VerdictDrop},
	)...)
}

// dialMatch is "daddr == d's address; meta l4proto == d's protocol; th dport
// == d's port", and "th sport == d.From" if that is set.
func dialMatch(d Dial) []expr.Any {
	a := d.Address.Addr().Unmap()
	proto := byte(unix.IPPROTO_UDP)
	if d.Network == "tcp" {
		proto = unix.IPPROTO_TCP
	}
	m := append(daddrIn(netip.PrefixFrom(a, a.BitLen())),
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{proto}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binary.BigEndian.AppendUint16(nil, d.Address.Port())},
	)
	if d.From != 0 {
		m = append(m,
			&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 0, Len: 2},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binary.BigEndian.AppendUint16(nil, d.From)},
		)
	}
	return m
}

// clampMSS is "meta l4proto tcp; tcp flags & syn != 0; tcp option maxseg size set rt
// mtu": it only ever lowers the size.
func clampMSS() []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_TCP}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 13, Len: 1},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 1, Mask: []byte{tcpFlagSYN}, Xor: []byte{0}},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: []byte{0}},
		&expr.Rt{Register: 1, Key: expr.RtTCPMSS},
		&expr.Byteorder{SourceRegister: 1, DestRegister: 1, Op: expr.ByteorderHton, Len: 2, Size: 2},
		&expr.Exthdr{SourceRegister: 1, Type: tcpOptMSS, Offset: 2, Len: 2, Op: expr.ExthdrOpTcpopt},
	}
}

// tcpOptMSS is TCPOPT_MAXSEG, tcpFlagSYN TH_SYN.
const (
	tcpOptMSS  = 2
	tcpFlagSYN = 2
)

// masquerade is "oifname != tp-space*; nfproto == p's family; saddr in p; masquerade
// to :MasqueradePorts". It keeps the port the space's own SNAT picked
// (applySpaceTable) unless another flow holds it.
func masquerade(p netip.Prefix) []expr.Any {
	return append(append(spaceLinkNot(expr.MetaKeyOIFNAME), addrIn(p, srcOffset(p.Addr()))...),
		&expr.Immediate{Register: 2, Data: binary.BigEndian.AppendUint16(nil, MasqueradePorts[0])},
		&expr.Immediate{Register: 3, Data: binary.BigEndian.AppendUint16(nil, MasqueradePorts[1])},
		&expr.Masq{ToPorts: true, RegProtoMin: 2, RegProtoMax: 3},
	)
}

// daddrIn is "nfproto == p's family; daddr in p".
func daddrIn(p netip.Prefix) []expr.Any { return addrIn(p, dstOffset(p.Addr())) }

// addrIn is "nfproto == p's family; <network header at off> in p".
func addrIn(p netip.Prefix, off uint32) []expr.Any {
	p = p.Masked()
	n := uint32(p.Addr().BitLen() / 8)
	return append(family(p.Addr()),
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: off, Len: n},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: n, Mask: prefixMask(p), Xor: make([]byte, n)},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: p.Addr().AsSlice()},
	)
}

func prefixMask(p netip.Prefix) []byte {
	mask := make([]byte, p.Addr().BitLen()/8)
	for i := range p.Bits() {
		mask[i/8] |= 0x80 >> (i % 8)
	}
	return mask
}

// family is "meta nfproto == a's family".
func family(a netip.Addr) []expr.Any {
	if a.Is4() {
		return nfprotoIs(unix.NFPROTO_IPV4)
	}
	return nfprotoIs(unix.NFPROTO_IPV6)
}

func nfprotoIs(nfproto byte) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyNFPROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{nfproto}},
	}
}

func srcOffset(a netip.Addr) uint32 {
	if a.Is4() {
		return 12
	}
	return 8
}

func dstOffset(a netip.Addr) uint32 {
	if a.Is4() {
		return 16
	}
	return 24
}

func drop(match []expr.Any) []expr.Any {
	return append(match, &expr.Counter{}, &expr.Verdict{Kind: expr.VerdictDrop})
}

func all(parts ...[]expr.Any) []expr.Any {
	var out []expr.Any
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func accept() []expr.Any { return []expr.Any{&expr.Verdict{Kind: expr.VerdictAccept}} }

// jump is "goto to".
func jump(to *nftables.Chain) []expr.Any {
	return []expr.Any{&expr.Verdict{Kind: expr.VerdictGoto, Chain: to.Name}}
}

// spaceLink compares the first bytes only, how nft matches "tp-space*".
func spaceLink(key expr.MetaKey) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: key, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte(LinkPrefix)},
	}
}

func spaceLinkNot(key expr.MetaKey) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: key, Register: 1},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: []byte(LinkPrefix)},
	}
}

// linkExact compares the name with its NUL terminator, as nft does for an exact
// iifname.
func linkExact(key expr.MetaKey, link string) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: key, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: append([]byte(link), 0)},
	}
}

func removeIsolation() error {
	c, err := nftables.New()
	if err != nil {
		return fmt.Errorf("nftables: %w", err)
	}
	for _, t := range []*nftables.Table{
		{Family: nftables.TableFamilyINet, Name: TableName},
		{Family: nftables.TableFamilyARP, Name: ArpTableName},
	} {
		c.AddTable(t)
		c.DelTable(t)
	}
	if err := c.Flush(); err != nil {
		return fmt.Errorf("nftables: remove isolation: %w", err)
	}
	return nil
}
