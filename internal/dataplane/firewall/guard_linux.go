//go:build linux && !android

package firewall

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"github.com/mdlayher/netlink"
	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// The table is owned by its name, so a successor finds what a crashed run
// left.
const (
	GuardTable  = "thinkpol-guard"
	outputChain = "output"
	guardSet    = "exempt6"
)

// lastPriority hooks a chain after every other at its hook (NF_IP_PRI_LAST),
// so a route chain that re-marks or reroutes a packet does so before ours sees
// it.
const lastPriority = nftables.ChainPriority(math.MaxInt32)

// IPv6Guard keeps IPv6 from leaving around the tunnel with one nftables table
// in a network namespace:
//
//	table inet thinkpol-guard {
//	  set exempt6 { type ipv6_addr; flags interval; elements = <Exempt.Ranges6> }
//	  chain output { type filter hook output priority 2147483647; policy accept;
//	    oifname "lo" accept
//	    oifname <TUN> accept
//	    meta nfproto != ipv6 accept
//	    meta mark <Mark> accept
//	    ip6 daddr @exempt6 accept
//	    icmpv6 type 133-137 ip6 hoplimit 255 accept          (neighbour discovery)
//	    icmpv6 type { 130-132, 143 } ip6 hoplimit 1 accept   (MLD)
//	    meta l4proto tcp counter reject with tcp reset
//	    counter reject with icmpx admin-prohibited
//	  }
//	}
//
// Refused, not dropped, so an app falls back to IPv4 or the tunnel at once.
// Neighbour discovery and MLD pass to any destination, but only with the hop
// limit they must carry, so they can't leave the link. Forwarded traffic isn't
// guarded: it is never bound to an interface, and routing (rule 5301) keeps it
// in the tunnel. Exempt.Upstreams need no rule: the direct DNS upstream's
// sockets carry Mark here.
//
// The table stays when the process dies, so a crash leaves IPv6 confined; the
// next start removes or replaces it.
type IPv6Guard struct {
	mu      sync.Mutex
	netns   int // -1 is the calling thread's
	applied *routetable.Exempt
	closed  bool
	capable bool
}

var _ routetable.Guard = (*IPv6Guard)(nil)

var errClosed = errors.New("firewall: the IPv6 guard is closed")

func NewIPv6Guard() *IPv6Guard { return &IPv6Guard{netns: -1} }

// NewIPv6GuardInNamespace takes a path like /run/netns/<name> or
// /proc/<pid>/ns/net, and doesn't enter the namespace.
func NewIPv6GuardInNamespace(path string) (*IPv6Guard, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("firewall: namespace %s: %w", path, err)
	}
	return &IPv6Guard{netns: fd}, nil
}

// sockbuf holds a batch with a country-sized set (about 40 bytes an element,
// two elements a range): the default socket buffers (~200 KiB) refuse one
// sendmsg that big, and overflow on the acks of a failing one. The watcher's
// socket gets it too, against bursts of events.
const sockbuf = 8 << 20

// elementsPerMessage keeps each message's element list under a netlink
// attribute's 64 KiB limit (an IPv6 element takes up to 36 bytes).
// google/nftables would split a longer list too, but numbers its elements in the
// attributes' 16-bit types, whose top two bits are flags.
const elementsPerMessage = 1024

// forceBuffers goes past the sysctl limits (SO_*BUFFORCE needs CAP_NET_ADMIN,
// which nftables needs anyway).
func forceBuffers(c *netlink.Conn) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	if err := raw.Control(func(fd uintptr) {
		serr = errors.Join(
			unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_SNDBUFFORCE, sockbuf),
			unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUFFORCE, sockbuf))
	}); err != nil {
		return err
	}
	return serr
}

func (g *IPv6Guard) conn() (*nftables.Conn, error) { return NFTConn(g.netns) }

// flush is a variable for the tests, which have the kernel refuse a batch.
var flush = (*nftables.Conn).Flush

// refuseHighDescriptor: past FD_SETSIZE google/nftables panics, for it waits with pselect.
// It goes with the version that has the library's pull request 352. The library doesn't
// close the connection that an option refuses.
func refuseHighDescriptor(c *netlink.Conn) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var high error
	if err := raw.Control(func(fd uintptr) {
		if fd >= unix.FD_SETSIZE {
			high = unix.EMFILE
		}
	}); err != nil {
		return err
	}
	if high != nil {
		_ = c.Close()
	}
	return high
}

// NFTConn's requests go to the network namespace netns, or with -1 to the calling thread's.
func NFTConn(netns int) (*nftables.Conn, error) {
	opts := []nftables.ConnOption{nftables.WithSockOptions(refuseHighDescriptor, forceBuffers)}
	if netns >= 0 {
		opts = append(opts, nftables.WithNetNSFd(netns))
	}
	c, err := nftables.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("firewall: nftables: %w", err)
	}
	return c, nil
}

// probe's answer is the only one that can make the guard unsupported: an error
// from any later request (an EOPNOTSUPP ack to a batch included) is an
// ordinary failure, retried.
func (g *IPv6Guard) probe(c *nftables.Conn) error {
	if g.capable {
		return nil
	}
	_, err := c.ListTablesOfFamily(nftables.TableFamilyINet)
	if err == nil {
		g.capable = true
		return nil
	}
	if noNFTables(err) {
		return fmt.Errorf("%w: %w", routetable.ErrGuardUnsupported, err)
	}
	return fmt.Errorf("firewall: nftables: %w", err)
}

// noNFTables reads the probe's error: without an nftables subsystem, nfnetlink
// answers a plain request with EINVAL, and one inside a batch with EOPNOTSUPP.
func noNFTables(err error) bool {
	for _, errno := range []unix.Errno{unix.EPROTONOSUPPORT, unix.EAFNOSUPPORT, unix.EOPNOTSUPP, unix.EINVAL} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

// Apply replaces the table in one transaction, so there is never a moment
// without a guard. Applying what is in place again still checks it: someone
// may have changed the table.
func (g *IPv6Guard) Apply(ctx context.Context, e routetable.Exempt) error {
	if e.TUN == "" {
		return errors.New("firewall: no TUN")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return errClosed
	}
	c, err := g.conn()
	if err != nil {
		return err
	}
	if err := g.probe(c); err != nil {
		return err
	}
	if g.applied != nil && g.applied.Equal(e) && whole(c, e) {
		return nil
	}
	g.applied = nil
	table := &nftables.Table{Family: nftables.TableFamilyINet, Name: GuardTable}
	// Add-then-delete-then-add replaces the table atomically whether or not it
	// was there.
	c.AddTable(table)
	c.DelTable(table)
	c.AddTable(table)
	set := &nftables.Set{Table: table, Name: guardSet, KeyType: nftables.TypeIP6Addr, Interval: true}
	if err := c.AddSet(set, nil); err != nil {
		return fmt.Errorf("firewall: guard set: %w", err)
	}
	elems := intervals(e.Ranges6())
	for len(elems) > 0 {
		n := min(len(elems), elementsPerMessage)
		if err := c.SetAddElements(set, elems[:n]); err != nil {
			return fmt.Errorf("firewall: guard set: %w", err)
		}
		elems = elems[n:]
	}
	accept := nftables.ChainPolicyAccept
	prio := lastPriority
	chain := c.AddChain(&nftables.Chain{
		Name: outputChain, Table: table, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookOutput, Priority: &prio, Policy: &accept,
	})
	for _, exprs := range guardRules(e, set.Name, set.ID) {
		c.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: exprs})
	}
	if err := flush(c); err != nil {
		return fmt.Errorf("firewall: apply the IPv6 guard: %w", err)
	}
	g.applied = &e
	return nil
}

func whole(c *nftables.Conn, e routetable.Exempt) bool {
	return wholeTable(c, GuardTable, []wantChain{{outputChain, *nftables.ChainHookOutput, guardRules(e, guardSet, 0)}},
		wantSet{guardSet, nftables.TypeIP6Addr, intervals(e.Ranges6())})
}

type wantSet struct {
	name     string
	keyType  nftables.SetDatatype
	elements []nftables.SetElement
}

// wantChain is one base chain; its priority is always lastPriority and its
// policy accept.
type wantChain struct {
	name  string
	hook  nftables.ChainHook
	rules [][]expr.Any
}

// wholeTable refuses any table flag (a dormant table filters nothing) and any
// extra chain (one setting the links' mark would run before ours). It dumps
// the sets: tens of milliseconds for a country-sized one, on each re-apply.
func wholeTable(c *nftables.Conn, name string, chains []wantChain, sets ...wantSet) bool {
	table, err := c.ListTableOfFamily(name, nftables.TableFamilyINet)
	if err != nil || table.Flags != 0 {
		return false
	}
	have, err := tableChains(c, name)
	if err != nil || len(have) != len(chains) {
		return false
	}
	for _, w := range chains {
		i := slices.IndexFunc(have, func(ch *nftables.Chain) bool { return ch.Name == w.name })
		if i < 0 {
			return false
		}
		chain := have[i]
		if chain.Hooknum == nil || *chain.Hooknum != w.hook ||
			chain.Priority == nil || *chain.Priority != lastPriority || chain.Policy == nil || *chain.Policy != nftables.ChainPolicyAccept {
			return false
		}
		rules, err := c.GetRules(table, chain)
		if err != nil || len(rules) != len(w.rules) {
			return false
		}
		for i, r := range rules {
			if !sameExprs(r.Exprs, w.rules[i]) {
				return false
			}
		}
	}
	for _, w := range sets {
		set, err := c.GetSetByName(table, w.name)
		if err != nil || !set.Interval || set.KeyType.Name != w.keyType.Name {
			return false
		}
		elems, err := c.GetSetElements(set)
		if err != nil || !sameElements(elems, w.elements) {
			return false
		}
	}
	return true
}

func tableChains(c *nftables.Conn, name string) ([]*nftables.Chain, error) {
	chains, err := c.ListChainsOfTableFamily(nftables.TableFamilyINet)
	if err != nil {
		return nil, err
	}
	var ours []*nftables.Chain
	for _, ch := range chains {
		if ch.Table != nil && ch.Table.Name == name {
			ours = append(ours, ch)
		}
	}
	return ours, nil
}

// sameExprs ignores what a dump and Apply always differ in: counters' values,
// the set's batch id, fields a dump fills in.
func sameExprs(got, want []expr.Any) bool {
	return len(got) == len(want) && reflect.DeepEqual(canonical(got), canonical(want))
}

func canonical(exprs []expr.Any) []expr.Any {
	out := make([]expr.Any, len(exprs))
	for i, x := range exprs {
		switch v := x.(type) {
		case *expr.Counter:
			out[i] = &expr.Counter{}
		case *expr.Lookup:
			l := *v
			l.SetID, l.IsDestRegSet = 0, false
			out[i] = &l
		case *expr.Payload:
			p := *v
			p.OperationType = expr.PayloadLoad
			out[i] = &p
		default:
			out[i] = x
		}
	}
	return out
}

func sameElements(got, want []nftables.SetElement) bool {
	if len(got) != len(want) {
		return false
	}
	key := func(e nftables.SetElement) string { return fmt.Sprintf("%x/%t", e.Key, e.IntervalEnd) }
	seen := make(map[string]int, len(want))
	for _, e := range want {
		seen[key(e)]++
	}
	for _, e := range got {
		k := key(e)
		if seen[k] == 0 {
			return false
		}
		seen[k]--
	}
	return true
}

// Close leaves the guard in place on a failure, for the next run's
// routetable.Clear.
func (g *IPv6Guard) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil
	}
	c, err := g.conn()
	if err == nil {
		err = g.probe(c)
		if err == nil {
			err = removeGuard(c)
		} else if errors.Is(err, routetable.ErrGuardUnsupported) {
			err = nil // no nf_tables: no table to remove
		}
	}
	if err != nil {
		return err
	}
	g.closed, g.applied = true, nil
	if g.netns >= 0 {
		_ = unix.Close(g.netns)
	}
	return nil
}

func removeGuard(c *nftables.Conn) error {
	table := &nftables.Table{Family: nftables.TableFamilyINet, Name: GuardTable}
	c.AddTable(table)
	c.DelTable(table)
	if err := flush(c); err != nil {
		return fmt.Errorf("firewall: remove the IPv6 guard: %w", err)
	}
	return nil
}

// recheckAfterOverflow: what an overflow lost may have come after the re-apply
// the first signal started.
const recheckAfterOverflow = time.Second

// Watch signals, coalesced, when the guard's table changes or events may have
// been lost. The guard's own Apply shows up too, and finds the table whole.
// The channel closes when ctx ends or the subscription breaks.
func (g *IPv6Guard) Watch(ctx context.Context) (<-chan struct{}, error) {
	ns, err := g.watchNamespace()
	if err != nil {
		return nil, err
	}
	nl, err := dialTableEvents(ns)
	if err != nil {
		return nil, err
	}
	return guardChanges(ctx, nl), nil
}

func (g *IPv6Guard) watchNamespace() (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return 0, errClosed
	}
	c, err := g.conn()
	if err == nil {
		err = g.probe(c)
	}
	if err != nil {
		return 0, err
	}
	return g.netns, nil
}

func dialTableEvents(ns int) (*netlink.Conn, error) {
	cfg := &netlink.Config{}
	if ns >= 0 {
		cfg.NetNS = ns
	}
	nl, err := netlink.Dial(unix.NETLINK_NETFILTER, cfg)
	if err != nil {
		return nil, fmt.Errorf("firewall: watch: %w", err)
	}
	if err := errors.Join(forceBuffers(nl), nl.JoinGroup(unix.NFNLGRP_NFTABLES)); err != nil {
		_ = nl.Close()
		return nil, fmt.Errorf("firewall: watch: %w", err)
	}
	return nl, nil
}

// guardChanges owns nl.
func guardChanges(ctx context.Context, nl *netlink.Conn) <-chan struct{} {
	out := make(chan struct{}, 1)
	signal := func() {
		select {
		case out <- struct{}{}:
		default:
		}
	}
	var mu sync.Mutex // guards done, so no late recheck sends on a closed out
	done := false
	recheck := func() {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			signal()
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = nl.Close() })
	go func() {
		defer func() {
			mu.Lock()
			done = true
			close(out)
			mu.Unlock()
		}()
		defer stop()
		defer func() { _ = nl.Close() }()
		receiveGuardEvents(ctx, nl, signal, recheck)
	}()
	return out
}

func receiveGuardEvents(ctx context.Context, nl *netlink.Conn, signal, recheck func()) {
	for {
		msgs, err := nl.Receive()
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, unix.ENOBUFS):
			signal() // something may have been lost
			time.AfterFunc(recheckAfterOverflow, recheck)
			continue
		case err != nil:
			return
		}
		for _, m := range msgs {
			if touchesGuard(m) {
				signal()
			}
		}
	}
}

// touchesGuard relies on each of these messages starting with the family
// (nfgenmsg) and having the table's name as attribute 1. Replacing a rule is a
// NEWRULE too.
func touchesGuard(m netlink.Message) bool {
	if m.Header.Type>>8 != unix.NFNL_SUBSYS_NFTABLES || len(m.Data) < 4 || m.Data[0] != unix.NFPROTO_INET {
		return false
	}
	switch m.Header.Type & 0xff {
	case unix.NFT_MSG_DELTABLE, unix.NFT_MSG_DELCHAIN, unix.NFT_MSG_DELRULE, unix.NFT_MSG_DELSET,
		unix.NFT_MSG_NEWTABLE, unix.NFT_MSG_NEWCHAIN,
		unix.NFT_MSG_NEWRULE, unix.NFT_MSG_NEWSETELEM, unix.NFT_MSG_DELSETELEM:
	default:
		return false
	}
	ad, err := netlink.NewAttributeDecoder(m.Data[4:])
	if err != nil {
		return false
	}
	for ad.Next() {
		if ad.Type() == 1 { // NFTA_{TABLE_NAME,CHAIN_TABLE,RULE_TABLE,SET_TABLE,SET_ELEM_LIST_TABLE}
			return ad.String() == GuardTable
		}
	}
	return false
}

// intervals makes an interval set's elements: each range's first address, and
// the address after its last flagged as an end. An interval with no end runs
// to the top.
func intervals(ranges []lists.Range) []nftables.SetElement {
	out := make([]nftables.SetElement, 0, 2*len(ranges))
	for _, r := range ranges {
		out = append(out, nftables.SetElement{Key: r.First.AsSlice()})
		if next := r.Last.Next(); next.IsValid() {
			out = append(out, nftables.SetElement{Key: next.AsSlice(), IntervalEnd: true})
		}
	}
	return out
}

func guardRules(e routetable.Exempt, setName string, setID uint32) [][]expr.Any {
	accept := &expr.Verdict{Kind: expr.VerdictAccept}
	rules := [][]expr.Any{
		append(oifname("lo"), accept),
		append(oifname(e.TUN), accept),
		{
			&expr.Meta{Key: expr.MetaKeyNFPROTO, Register: 1},
			&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: []byte{unix.NFPROTO_IPV6}},
			accept,
		},
	}
	if e.Mark != 0 {
		rules = append(rules, []expr.Any{
			&expr.Meta{Key: expr.MetaKeyMARK, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binary.NativeEndian.AppendUint32(nil, e.Mark)},
			accept,
		})
	}
	rules = append(rules,
		[]expr.Any{
			&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 24, Len: 16},
			&expr.Lookup{SourceRegister: 1, SetName: setName, SetID: setID},
			accept,
		},
		append(append(icmpv6Type(), &expr.Range{Op: expr.CmpOpEq, Register: 1, FromData: []byte{133}, ToData: []byte{137}}), hopLimit(255, accept)...),
		append(append(icmpv6Type(), &expr.Range{Op: expr.CmpOpEq, Register: 1, FromData: []byte{130}, ToData: []byte{132}}), hopLimit(1, accept)...),
		append(append(icmpv6Type(), &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{143}}), hopLimit(1, accept)...),
		[]expr.Any{
			&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_TCP}},
			&expr.Counter{},
			&expr.Reject{Type: unix.NFT_REJECT_TCP_RST},
		},
		[]expr.Any{
			&expr.Counter{},
			&expr.Reject{Type: unix.NFT_REJECT_ICMPX_UNREACH, Code: unix.NFT_REJECT_ICMPX_ADMIN_PROHIBITED},
		},
	)
	return rules
}

// oifname compares the whole name and its NUL, as nft does for an exact name.
func oifname(name string) []expr.Any { return ifname(expr.MetaKeyOIFNAME, name) }

func iifname(name string) []expr.Any { return ifname(expr.MetaKeyIIFNAME, name) }

func ifname(key expr.MetaKey, name string) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: key, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: append([]byte(name), 0)},
	}
}

func icmpv6Type() []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_ICMPV6}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 0, Len: 1},
	}
}

func hopLimit(n byte, verdict expr.Any) []expr.Any {
	return []expr.Any{
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 7, Len: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{n}},
		verdict,
	}
}
