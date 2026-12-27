//go:build linux && !android

package supervisor

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const SpaceTableName = "thinkpol-space"

// spaceEgress: on is whether the space has egress at all: granted, with a way out, or
// with one named, whose absence is refused aloud. dials are what only the worker may
// send to: the learned addresses and, with Options.EgressInterface, Space.Dials.
type spaceEgress struct {
	on     bool
	family [2]bool
	dials  []Dial
}

func (e spaceEgress) sameFamilies(o spaceEgress) bool { return e.on == o.on && e.family == o.family }

func (e spaceEgress) same(o spaceEgress) bool {
	return e.sameFamilies(o) && slices.Equal(e.dials, o.dials)
}

type spaceTable struct {
	c            *nftables.Conn
	forward, nat *nftables.Chain
}

// newSpaceTable replaces the table atomically: add, delete, add, so the delete holds
// whether or not it was there.
func newSpaceTable(c *nftables.Conn) *spaceTable {
	table := &nftables.Table{Family: nftables.TableFamilyINet, Name: SpaceTableName}
	c.AddTable(table)
	c.DelTable(table)
	c.AddTable(table)
	policyDrop, policyAccept := nftables.ChainPolicyDrop, nftables.ChainPolicyAccept
	return &spaceTable{
		c: c,
		forward: c.AddChain(&nftables.Chain{
			Name: "forward", Table: table, Type: nftables.ChainTypeFilter,
			Hooknum: nftables.ChainHookForward, Priority: nftables.ChainPriorityFilter, Policy: &policyDrop,
		}),
		nat: c.AddChain(&nftables.Chain{
			Name: "postrouting", Table: table, Type: nftables.ChainTypeNAT,
			Hooknum: nftables.ChainHookPostrouting, Priority: nftables.ChainPriorityNATSource, Policy: &policyAccept,
		}),
	}
}

func (st *spaceTable) add(chain *nftables.Chain, exprs ...expr.Any) {
	st.c.AddRule(&nftables.Rule{Table: chain.Table, Chain: chain, Exprs: exprs})
}

// established is "<match>; ct state established,related; accept".
func established(match []expr.Any) []expr.Any {
	return append(append(match, ctState(expr.CtStateBitESTABLISHED|expr.CtStateBitRELATED)...),
		accept()...)
}

// applySpaceTable replaces the space's own egress table in the namespace ns:
//
//	table inet thinkpol-space {
//	  chain forward { hook forward priority filter; policy drop;
//	    per learned address and, with Options.EgressInterface, per dial:
//	      oifname veth0 daddr A meta l4proto <proto> th dport P reject with icmpx no-route
//	    ct state established,related accept
//	    per family with egress: oifname veth0 meta nfproto <family> accept
//	    per family without, when the space has egress:
//	      oifname veth0 meta nfproto <family> reject with icmpx no-route }
//	  chain postrouting { type nat hook postrouting priority srcnat;
//	    oifname veth0 ip saddr != <transit IPv4> snat to <transit IPv4>:MasqueradePorts fully-random
//	    oifname veth0 ip6 saddr != <transit IPv6> snat to [<transit IPv6>]:MasqueradePorts fully-random }
//	}
//
// The worker owns this table's namespace and could change it, so the root
// namespace enforces the same egress again. A family the node can't egress is
// refused at once, so clients fall back to the other instead of timing out. Past this
// table a member's packet to a dial's endpoint looks like the worker's own, which
// leaves by the uplink. The
// SNAT's source port is within the range the root's masquerade keeps.
func applySpaceTable(ns *os.File, t transit, e spaceEgress) error {
	c, err := nftables.New(nftables.WithNetNSFd(int(ns.Fd())))
	if err != nil {
		return fmt.Errorf("nftables: %w", err)
	}
	st := newSpaceTable(c)
	toRoot := func() []expr.Any { return linkExact(expr.MetaKeyOIFNAME, SpaceInterface) }
	for _, d := range e.dials {
		st.add(st.forward, all(toRoot(), dialMatch(d), noRoute())...)
	}
	st.add(st.forward, established(nil)...)
	if e.on {
		for i, p := range t.space {
			verdict := noRoute()
			if e.family[i] {
				verdict = accept()
			}
			st.add(st.forward, all(toRoot(), family(p.Addr()), verdict)...)
		}
	}
	for _, p := range t.space {
		st.add(st.nat, snat(p.Addr())...)
	}
	if err := c.Flush(); err != nil {
		return fmt.Errorf("nftables: the space's egress table: %w", err)
	}
	return nil
}

// noRoute is "counter; reject with icmpx no-route".
func noRoute() []expr.Any {
	return []expr.Any{&expr.Counter{}, &expr.Reject{Type: unix.NFT_REJECT_ICMPX_UNREACH, Code: unix.NFT_REJECT_ICMPX_NO_ROUTE}}
}

// snat is "oifname veth0; nfproto == a's family; saddr != a; snat to
// a:MasqueradePorts fully-random".
func snat(a netip.Addr) []expr.Any {
	nfproto := uint32(unix.NFPROTO_IPV6)
	if a.Is4() {
		nfproto = unix.NFPROTO_IPV4
	}
	return append(append(linkExact(expr.MetaKeyOIFNAME, SpaceInterface), family(a)...),
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: srcOffset(a), Len: uint32(a.BitLen() / 8)},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: a.AsSlice()},
		&expr.Immediate{Register: 1, Data: a.AsSlice()},
		&expr.Immediate{Register: 2, Data: binary.BigEndian.AppendUint16(nil, MasqueradePorts[0])},
		&expr.Immediate{Register: 3, Data: binary.BigEndian.AppendUint16(nil, MasqueradePorts[1])},
		&expr.NAT{Type: expr.NATTypeSourceNAT, Family: nfproto, RegAddrMin: 1, RegProtoMin: 2, RegProtoMax: 3, FullyRandom: true},
	)
}

// flushFlows deletes the conntrack entries a slot's transit addresses started, so a
// changed egress (or a reused slot) carries none of its old flows on.
func flushFlows(t transit) error {
	var errs []error
	for _, p := range t.space {
		f := &netlink.ConntrackFilter{}
		if err := f.AddIP(netlink.ConntrackOrigSrcIP, net.IP(p.Addr().AsSlice())); err != nil {
			return err
		}
		fam := netlink.InetFamily(unix.AF_INET6)
		if p.Addr().Is4() {
			fam = unix.AF_INET
		}
		if _, err := netlink.ConntrackDeleteFilters(netlink.ConntrackTable, fam, f); err != nil {
			errs = append(errs, fmt.Errorf("conntrack: flush %v: %w", p.Addr(), err))
		}
	}
	return errors.Join(errs...)
}

func (f *rootForwarding) on() [2]bool {
	var out [2]bool
	for i, key := range forwardingKeys {
		v, err := f.sys.Read(key)
		out[i] = err == nil && v == "1"
	}
	return out
}
