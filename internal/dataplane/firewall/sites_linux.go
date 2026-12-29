//go:build linux && !android

package firewall

import (
	"encoding/binary"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

const (
	SitesTable = "thinkpol-sites"
	sitesMap4  = "sites4"
	sitesMap6  = "sites6"
)

// Sites sends packets to a direct site's address to the real one with one nftables table:
//
//	table inet thinkpol-sites {
//	  map sites4 { type ipv4_addr : ipv4_addr; flags timeout; timeout 30s; elements = <site> : <real> }
//	  map sites6 { type ipv6_addr : ipv6_addr; flags timeout; timeout 30s; elements = <site> : <real> }
//	  chain mark-out { type filter hook output priority mangle; policy accept;
//	    ip daddr @sites4 meta mark set <Mark>
//	  }
//	  chain to-real-out { type nat hook output priority dstnat; policy accept;
//	    dnat ip to ip daddr map @sites4
//	  }
//	  chain to-real-in { type nat hook prerouting priority dstnat; policy accept;
//	    dnat ip to ip daddr map @sites4
//	  }
//	  chain mark-in { type filter hook prerouting priority dstnat + 1; policy accept;
//	    ct status dnat ct original ip daddr @sites4 meta mark set <Mark>
//	  }
//	  chain source { type nat hook postrouting priority srcnat; policy accept;
//	    meta mark <Mark> ct original ip daddr 240.0.0.0/5 masquerade
//	  }
//	  chain last { type filter hook postrouting priority srcnat + 1; policy accept;
//	    oifname != <TUN> ip daddr 240.0.0.0/5 counter drop
//	  }
//	}
//
// and the same for IPv6. The site's address is routed into the TUN, so a packet that isn't
// translated goes there or nowhere. The mark takes the translated one around the tunnel. An
// answer has it as well, for a strict rp_filter to look for the way back with.
//
// The kernel translates a connection's packets for as long as it lasts, but without an entry they
// have no mark: they turn to the TUN, for which their source is wrong, and the kernel forgets the
// connection and drops the packet. The next one goes into the TUN with the site's address.
// Containers' packets take the same way, by the prerouting chains.
//
// The table stays when the process dies, with entries that run out.
type Sites struct {
	netns   int // -1 is the calling thread's
	tun     string
	timeout time.Duration

	mu     sync.Mutex
	held   map[netip.Addr]netip.Addr
	closed bool
}

// NewSites replaces what a run before left. It fails where the kernel can't do it: that takes
// Linux 5.2, for NAT in an inet table.
func NewSites(tun string, timeout time.Duration) (*Sites, error) {
	return newSites(-1, tun, timeout)
}

func NewSitesInNamespace(path, tun string, timeout time.Duration) (*Sites, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("firewall: namespace %s: %w", path, err)
	}
	s, err := newSites(fd, tun, timeout)
	if err != nil {
		_ = unix.Close(fd)
	}
	return s, err
}

func newSites(netns int, tun string, timeout time.Duration) (*Sites, error) {
	s := &Sites{netns: netns, tun: tun, timeout: timeout}
	if err := s.build(nil); err != nil {
		return nil, err
	}
	return s, nil
}

// SitesSupported has the kernel check the table, and leaves nothing of it.
func SitesSupported() error {
	c, err := NFTConn(-1)
	if err != nil {
		return err
	}
	s := &Sites{tun: "lo", timeout: DirectTimeout}
	probe := &nftables.Table{Family: nftables.TableFamilyINet, Name: SitesTable + "-probe"}
	if err := s.add(c, probe, nil); err != nil {
		return err
	}
	c.DelTable(probe)
	if err := flush(c); err != nil {
		return fmt.Errorf("firewall: sites: %w", err)
	}
	return nil
}

// SitesAnswered is whether the kernel takes what answers a direct site's packets: a strict
// rp_filter looks for the way back without the mark, and finds the tunnel, unless
// src_valid_mark is on.
func SitesAnswered() bool { return sitesAnswered("/proc") }

func sitesAnswered(proc string) bool {
	strict, err := strictReversePath(proc)
	if err != nil || strict == "" {
		return true
	}
	by := func(of string) bool {
		b, _ := os.ReadFile(filepath.Join(proc, "sys/net/ipv4/conf", of, "src_valid_mark"))
		return strings.TrimSpace(string(b)) == "1"
	}
	return by("all") || by(strict)
}

func (s *Sites) table() *nftables.Table {
	return &nftables.Table{Family: nftables.TableFamilyINet, Name: SitesTable}
}

// Set also puts back a table that somebody removed.
func (s *Sites) Set(direct map[netip.Addr]netip.Addr) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.set(direct)
}

// set holds mu.
func (s *Sites) set(direct map[netip.Addr]netip.Addr) error {
	if s.closed {
		return nil
	}
	c, err := NFTConn(s.netns)
	if err != nil {
		return err
	}
	for _, m := range s.maps(s.table()) {
		c.FlushSet(m)
		if err := addElements(c, m, elementsOf(m, direct)); err != nil {
			return err
		}
	}
	if flush(c) != nil {
		return s.build(direct)
	}
	s.held = maps.Clone(direct)
	return nil
}

func (s *Sites) Add(site, real netip.Addr) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[site] == real {
		return nil
	}
	all := map[netip.Addr]netip.Addr{}
	maps.Copy(all, s.held)
	all[site] = real
	return s.set(all)
}

func (s *Sites) build(direct map[netip.Addr]netip.Addr) error {
	c, err := NFTConn(s.netns)
	if err != nil {
		return err
	}
	c.AddTable(s.table())
	c.DelTable(s.table())
	if err := s.add(c, s.table(), direct); err != nil {
		return err
	}
	if err := flush(c); err != nil {
		return fmt.Errorf("firewall: sites: %w", err)
	}
	s.held = maps.Clone(direct)
	return nil
}

// Close removes the table: an open connection to a direct site ends with it.
func (s *Sites) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if err := clearSites(s.netns); err != nil {
		return err
	}
	s.closed = true
	if s.netns >= 0 {
		_ = unix.Close(s.netns)
	}
	return nil
}

// ClearSites removes what a dead run left.
func ClearSites() error { return clearSites(-1) }

func clearSites(netns int) error {
	c, err := NFTConn(netns)
	if err != nil {
		return err
	}
	table := &nftables.Table{Family: nftables.TableFamilyINet, Name: SitesTable}
	c.AddTable(table)
	c.DelTable(table)
	if err := flush(c); err != nil && !noNFTables(err) {
		return fmt.Errorf("firewall: remove the sites: %w", err)
	}
	return nil
}

func (s *Sites) maps(t *nftables.Table) [2]*nftables.Set {
	of := func(name string, a nftables.SetDatatype) *nftables.Set {
		return &nftables.Set{Table: t, Name: name, IsMap: true, KeyType: a, DataType: a, HasTimeout: true, Timeout: s.timeout}
	}
	return [2]*nftables.Set{of(sitesMap4, nftables.TypeIPAddr), of(sitesMap6, nftables.TypeIP6Addr)}
}

func elementsOf(m *nftables.Set, direct map[netip.Addr]netip.Addr) []nftables.SetElement {
	var out []nftables.SetElement
	for site, real := range direct {
		if site.Is4() == (m.Name == sitesMap4) {
			out = append(out, nftables.SetElement{Key: site.AsSlice(), Val: real.AsSlice()})
		}
	}
	return out
}

func (s *Sites) add(c *nftables.Conn, t *nftables.Table, direct map[netip.Addr]netip.Addr) error {
	c.AddTable(t)
	known := s.maps(t)
	for _, m := range known {
		if err := c.AddSet(m, nil); err != nil {
			return fmt.Errorf("firewall: sites: %w", err)
		}
		if err := addElements(c, m, elementsOf(m, direct)); err != nil {
			return err
		}
	}
	accept := nftables.ChainPolicyAccept
	chain := func(name string, kind nftables.ChainType, hook *nftables.ChainHook, at nftables.ChainPriority, rule func(v6 bool) []expr.Any) {
		of := c.AddChain(&nftables.Chain{Name: name, Table: t, Type: kind, Hooknum: hook, Priority: &at, Policy: &accept})
		for _, v6 := range []bool{false, true} {
			c.AddRule(&nftables.Rule{Table: t, Chain: of, Exprs: rule(v6)})
		}
	}
	real := func(v6 bool) expr.Any {
		m := known[0]
		if v6 {
			m = known[1]
		}
		return &expr.Lookup{SourceRegister: 1, DestRegister: 1, IsDestRegSet: true, SetName: m.Name, SetID: m.ID}
	}
	toReal := func(v6 bool) []expr.Any {
		f := family(v6)
		return append(nfproto(f), daddr(v6), real(v6), &expr.NAT{Type: expr.NATTypeDestNAT, Family: uint32(f), RegAddrMin: 1})
	}
	chain("mark-out", nftables.ChainTypeFilter, nftables.ChainHookOutput, *nftables.ChainPriorityMangle, func(v6 bool) []expr.Any {
		return append(append(nfproto(family(v6)), daddr(v6), real(v6)), setMark()...)
	})
	chain("to-real-out", nftables.ChainTypeNAT, nftables.ChainHookOutput, *nftables.ChainPriorityNATDest, toReal)
	chain("to-real-in", nftables.ChainTypeNAT, nftables.ChainHookPrerouting, *nftables.ChainPriorityNATDest, toReal)
	chain("mark-in", nftables.ChainTypeFilter, nftables.ChainHookPrerouting, *nftables.ChainPriorityNATDest+1, func(v6 bool) []expr.Any {
		const dnat = 1 << 5 // IPS_DST_NAT
		return append(append(nfproto(family(v6)),
			&expr.Ct{Register: 1, Key: expr.CtKeySTATUS},
			&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: binaryutil.NativeEndian.PutUint32(dnat), Xor: make([]byte, 4)},
			&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: make([]byte, 4)},
			asked(v6), real(v6)), setMark()...)
	})
	chain("source", nftables.ChainTypeNAT, nftables.ChainHookPostrouting, *nftables.ChainPriorityNATSource, func(v6 bool) []expr.Any {
		return append(append(append(nfproto(family(v6)), marked(routetable.Mark)...), append([]expr.Any{asked(v6)}, ofASite(v6)...)...), &expr.Masq{})
	})
	chain("last", nftables.ChainTypeFilter, nftables.ChainHookPostrouting, *nftables.ChainPriorityNATSource+1, func(v6 bool) []expr.Any {
		out := oifname(s.tun)
		out[len(out)-1].(*expr.Cmp).Op = expr.CmpOpNeq
		return append(append(append(append(out, nfproto(family(v6))...), daddr(v6)), ofASite(v6)...), &expr.Counter{}, &expr.Verdict{Kind: expr.VerdictDrop})
	})
	return nil
}

func family(v6 bool) byte {
	if v6 {
		return unix.NFPROTO_IPV6
	}
	return unix.NFPROTO_IPV4
}

// asked is the address that the connection was opened to.
func asked(v6 bool) expr.Any {
	key := expr.CtKeyDSTIP
	if v6 {
		key = expr.CtKeyDSTIP6
	}
	return &expr.Ct{Register: 1, Key: key, OptDirection: true, Direction: expr.CtDirOriginal}
}

// ofASite is whether the address in register 1 is one.
func ofASite(v6 bool) []expr.Any {
	for _, p := range dns.SiteRanges() {
		if p.Addr().Is6() != v6 {
			continue
		}
		size := uint32(p.Addr().BitLen() / 8)
		mask := make([]byte, size)
		for i := range p.Bits() {
			mask[i/8] |= 0x80 >> (i % 8)
		}
		return []expr.Any{
			&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: size, Mask: mask, Xor: make([]byte, size)},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: p.Addr().AsSlice()},
		}
	}
	return nil
}

func marked(mark uint32) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyMARK, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binary.NativeEndian.AppendUint32(nil, mark)},
	}
}
