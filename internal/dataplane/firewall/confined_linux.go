//go:build linux && !android

package firewall

import (
	"encoding/binary"
	"net/netip"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// AddReach adds a chain to table that confines user to r:
//
//	chain <name> { type filter hook output priority filter; policy accept;
//	  meta skuid <user> ct state established accept
//	  per site: meta skuid <user> daddr A meta l4proto tcp th dport P accept
//	  per UDP port: meta skuid <user> meta l4proto udp th sport P accept
//	  meta skuid <user> drop }
//
// What another process has of the user's connections is confined too.
func AddReach(c *nftables.Conn, table *nftables.Table, name string, user uint32, r Reach) {
	accept := nftables.ChainPolicyAccept
	chain := c.AddChain(&nftables.Chain{Name: name, Table: table, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityFilter, Policy: &accept})
	add := func(then expr.VerdictKind, match ...expr.Any) {
		c.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: append(append(skuid(user), match...), verdict(then)...)})
	}
	add(expr.VerdictAccept,
		&expr.Ct{Register: 1, Key: expr.CtKeySTATE},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: binaryutil.NativeEndian.PutUint32(expr.CtStateBitESTABLISHED), Xor: make([]byte, 4)},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: make([]byte, 4)})
	for _, s := range r.Sites {
		add(expr.VerdictAccept, at(unix.IPPROTO_TCP, s)...)
	}
	for _, p := range r.UDP {
		add(expr.VerdictAccept, port(unix.IPPROTO_UDP, sourcePort, p.Port())...)
	}
	add(expr.VerdictDrop)
}

const confinedChain = "confined"

// addConfined has h's connections to its sites marked, as its listeners' sockets are, and
// nothing of h's pass the TUN. out comes before every chain that asks for the mark.
func addConfined(c *nftables.Conn, table *nftables.Table, out *nftables.Chain, h *Confined) {
	add := func(chain *nftables.Chain, exprs ...expr.Any) {
		c.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: exprs})
	}
	add(out, append(append(skuid(h.User), oifname(h.TUN)...), verdict(expr.VerdictDrop)...)...)
	for _, s := range h.Sites {
		add(out, append(append(skuid(h.User), at(unix.IPPROTO_TCP, s)...), setMark()...)...)
	}
	AddReach(c, table, confinedChain, h.User, h.Reach)
	accept := nftables.ChainPolicyAccept
	in := c.AddChain(&nftables.Chain{Name: "input", Table: table, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookInput, Priority: nftables.ChainPriorityFilter, Policy: &accept})
	for proto, listeners := range map[byte][]netip.AddrPort{unix.IPPROTO_UDP: h.UDP, unix.IPPROTO_TCP: h.TCP} {
		for _, l := range listeners {
			add(in, append(append(iifname(h.TUN), at(proto, l)...), verdict(expr.VerdictDrop)...)...)
		}
	}
}

func skuid(user uint32) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeySKUID, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.NativeEndian.PutUint32(user)},
	}
}

// at is what goes to there, or if it has no address to that port by its family.
func at(proto byte, there netip.AddrPort) []expr.Any {
	a, family := there.Addr().Unmap(), byte(unix.NFPROTO_IPV6)
	if a.Is4() {
		family = unix.NFPROTO_IPV4
	}
	match := nfproto(family)
	if !a.IsUnspecified() {
		match = append(match, daddr(!a.Is4()), &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: a.AsSlice()})
	}
	return append(match, port(proto, destinationPort, there.Port())...)
}

const sourcePort, destinationPort = 0, 2 // their offsets in UDP's header and TCP's

func port(proto byte, offset uint32, p uint16) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{proto}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: offset, Len: 2},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binary.BigEndian.AppendUint16(nil, p)},
	}
}

func setMark() []expr.Any {
	return []expr.Any{
		&expr.Immediate{Register: 1, Data: binaryutil.NativeEndian.PutUint32(routetable.Mark)},
		&expr.Meta{Key: expr.MetaKeyMARK, Register: 1, SourceRegister: true},
	}
}

// verdict counts what it drops.
func verdict(kind expr.VerdictKind) []expr.Any {
	if kind == expr.VerdictDrop {
		return []expr.Any{&expr.Counter{}, &expr.Verdict{Kind: kind}}
	}
	return []expr.Any{&expr.Verdict{Kind: kind}}
}
