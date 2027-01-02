package router

import (
	"encoding/binary"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/checksum"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
)

// Broadcasts is what becomes of the broadcasts of this machine's programs: what they send to
// everybody on the network, or to a group. Without Hearers they are left to the rules, as
// any packet.
type Broadcasts struct {
	// Hearers get a copy each, and theirs are heard here.
	Hearers []Hearer
	// Own is the node as its hearers know it.
	Own Hearer
	// Address is the overlay's own address for everybody, if nobody has it.
	Address netip.Addr
	// MTU is the longest packet that an egress takes.
	MTU int
	// Repeat, if set, sends a packet to the machine's local network as well, from its address
	// there. It never waits and keeps nothing of the packet.
	Repeat func(packet []byte)
}

// Hearer is a node's addresses. V6 isn't valid where the overlay carries no IPv6.
type Hearer struct{ V4, V6 netip.Addr }

var everybody = netip.AddrFrom4([4]byte{255, 255, 255, 255})

// toAll is whether dst is everybody's or a group's.
func (b *Broadcasts) toAll(dst netip.Addr) bool {
	return dst.IsMulticast() || dst == everybody || dst == b.Address
}

// reach is how far a broadcast goes.
type reach int

const (
	nowhere reach = iota
	atHome        // to the local network alone
	everywhere
)

// reachOf is the one list of what isn't carried into the space. Everything else is, whatever
// its protocol. Of an IPv4 packet in pieces p is the first.
func reachOf(p []byte) reach {
	head, protocol := packet.HeadOf(p), p[6]
	if p[0]>>4 == 4 {
		protocol = p[9]
	}
	if len(p) < head+8 {
		return nowhere
	}
	switch protocol {
	case 0, 43, 44, 60: // an IPv6 header more: MLD has one, and the pieces of a long packet
		return nowhere
	case 2, 9, 88, 89, 103, 112, 124: // IGMP, routers' IGRP, EIGRP, OSPF, PIM, VRRP, IS-IS
		return nowhere
	case 4, 41, 47: // a packet in a packet, which would get past this list
		return nowhere
	case packet.ICMP4, packet.ICMP6: // but a ping it sets addresses, routes and packet sizes
		if t := p[head]; protocol == packet.ICMP4 && (t == 0 || t == 8) || protocol == packet.ICMP6 && (t == 128 || t == 129) {
			return everywhere
		}
		return nowhere
	case packet.UDP:
	default:
		return everywhere
	}
	switch binary.BigEndian.Uint16(p[head+2:]) {
	case 67, 68, 546, 547: // DHCP gives addresses, routes and DNS servers
		return nowhere
	case 520, 521, 646, 698, 1985, 2029, 3222, 6696: // routers' RIP, RIPng, LDP, OLSR, HSRP, GLBP, Babel
		return nowhere
	case 138: // NetBIOS datagrams have the sender's address inside, which is the space's
		return nowhere
	case 137, 5353, 5355: // NetBIOS, mDNS and LLMNR: a member could answer for a name at home
		// At home a question alone: an answer would give this machine's address in the space.
		if len(p) > head+10 && p[head+10]&0xf8 == 0 {
			return atHome
		}
		return nowhere
	}
	return everywhere
}

const (
	ip4InIP, ip6InIP = 4, 41 // RFC 2003, RFC 4213
	outerHeader      = 20
	// copiesPerSecond bounds the bytes of all copies together, each way.
	copiesPerSecond = 125_000
)

// turnstile is one way, into the space or out of it.
type turnstile struct {
	mu sync.Mutex
	// full is when the second's worth that it holds will be there again.
	full time.Time
	// pieces are the latest long packets whose first piece had the reach; next is the oldest.
	pieces [16]decided
	next   int
}

type decided struct {
	of    pieceOf
	reach reach
}

// pieceOf is what the pieces of one packet have in common.
type pieceOf struct {
	src, dst [4]byte
	protocol byte
	id       uint16
}

// reachOf has the first piece of a long IPv4 packet decide for the rest. One that comes ahead
// of it goes nowhere, as does one with options, a route of the sender's own among them.
func (t *turnstile) reachOf(p []byte) reach {
	switch {
	case p[0]>>4 == 4 && p[0] != 0x45:
		return nowhere
	case p[0]>>4 != 4 || !packet.Fragment(p):
		return reachOf(p)
	}
	of := pieceOf{[4]byte(p[12:]), [4]byte(p[16:]), p[9], binary.BigEndian.Uint16(p[4:])}
	t.mu.Lock()
	defer t.mu.Unlock()
	at := slices.IndexFunc(t.pieces[:], func(d decided) bool { return d.of == of })
	if binary.BigEndian.Uint16(p[6:])&0x1fff != 0 {
		if at < 0 {
			return nowhere
		}
		return t.pieces[at].reach
	}
	if at < 0 {
		at, t.next = t.next, (t.next+1)%len(t.pieces)
	}
	t.pieces[at] = decided{of, reachOf(p)}
	return t.pieces[at].reach
}

// take is whether there is room for n bytes. The last may be more than there is.
func (t *turnstile) take(n int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if t.full.Before(now) {
		t.full = now
	}
	if t.full.Sub(now) >= time.Second {
		return false
	}
	t.full = t.full.Add(time.Duration(n) * time.Second / copiesPerSecond)
	return true
}

// broadcast takes a packet of this machine's to everybody or a group. It may change p.
func (r *Router) broadcast(c *compiled, p []byte) {
	b := &c.broadcasts
	src, dst, _ := packet.Addresses(p)
	linkLocal := src.Is6() && src.IsLinkLocalUnicast() && b.Own.V6.IsValid()
	to := r.sending.reachOf(p)
	if to == nowhere || src != b.Own.V4 && src != b.Own.V6 && !linkLocal {
		r.c.keptBack.Add(1)
		return
	}
	if b.Repeat != nil && dst != b.Address {
		b.Repeat(p)
	}
	if to != everywhere {
		return
	}
	if linkLocal {
		checksum.SetSource(p, b.Own.V6) // the one address of this machine that they can answer
	}
	pieces := [][]byte{p}
	if most := b.MTU - outerHeader; len(p) > most {
		if src.Is6() {
			r.c.tooLarge.Add(1)
			return
		}
		r.cuts++
		pieces = cut(p, most, r.cuts)
	}
	for _, p := range pieces {
		r.copyToHearers(c, p)
	}
}

func (r *Router) copyToHearers(c *compiled, p []byte) {
	b := &c.broadcasts
	out := make([]byte, outerHeader+len(p))
	out[0], out[8], out[9] = 0x45, 64, ip4InIP
	if p[0]>>4 == 6 {
		out[9] = ip6InIP
	}
	binary.BigEndian.PutUint16(out[2:], uint16(len(out)))
	copy(out[12:], b.Own.V4.AsSlice())
	copy(out[outerHeader:], p)
	for _, h := range b.Hearers {
		if !r.sending.take(len(out)) {
			r.c.overLimit.Add(1)
			continue
		}
		copy(out[16:], h.V4.AsSlice())
		checksum.Fix(out)
		e, ok := c.classify(h.V4)
		r.send(out, e, ok)
	}
}

// cut makes pieces of most bytes at most out of an IPv4 packet, whole or a piece itself. It
// leaves p as it is.
func cut(p []byte, most int, id uint16) (out [][]byte) {
	const more, dontCut, offset = 0x2000, 0x4000, 0x1fff
	was, body, each := binary.BigEndian.Uint16(p[6:]), p[20:], (most-20)&^7
	for at := 0; at < len(body); at += each {
		end := min(at+each, len(body))
		q := append(slices.Clone(p[:20]), body[at:end]...)
		place := was&offset + uint16(at/8) | was&more
		if end < len(body) {
			place |= more
		}
		binary.BigEndian.PutUint16(q[2:], uint16(len(q)))
		if was&dontCut != 0 {
			binary.BigEndian.PutUint16(q[4:], id) // it may have none of its own
		}
		binary.BigEndian.PutUint16(q[6:], place)
		checksum.Fix(q)
		out = append(out, q)
	}
	return out
}

// copied is whether p, from a peer, is a copy of a broadcast.
func (c *compiled) copied(p []byte) bool {
	if len(c.broadcasts.Hearers) == 0 || len(p) < 2*outerHeader || p[0] != 0x45 || p[9] != ip4InIP && p[9] != ip6InIP {
		return false
	}
	_, to, _ := packet.Addresses(p)
	_, dst, ok := packet.Addresses(p[outerHeader:])
	return ok && c.local[to] && c.broadcasts.toAll(dst)
}

// hear gives the broadcast in b, a copy, to this machine's programs alone. It comes from a
// member, and is held to the sender's own rule.
func (r *Router) hear(c *compiled, b []byte, offset int) {
	p := b[offset+outerHeader:]
	from, _, _ := packet.Addresses(b[offset:])
	src, _, _ := packet.Addresses(p)
	i := slices.IndexFunc(c.broadcasts.Hearers, func(h Hearer) bool { return h.V4 == from })
	switch {
	case i < 0 || src != from && src != c.broadcasts.Hearers[i].V6 || r.hearing.reachOf(p) != everywhere:
		r.c.keptBack.Add(1)
	case !r.hearing.take(len(p)):
		r.c.overLimit.Add(1)
	default:
		if _, err := r.tun.Write([][]byte{b}, offset+outerHeader); err == nil {
			r.c.heard.Add(1)
		}
	}
}
