package lists

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sort"
)

// span is inclusive.
type span struct{ first, last u128 }

func cmpSpan(a, b span) int {
	switch {
	case a.first.less(b.first):
		return -1
	case b.first.less(a.first):
		return 1
	case a.last.less(b.last):
		return -1
	case b.last.less(a.last):
		return 1
	}
	return 0
}

// Builder collects prefixes and ranges for a [Set]. The zero Builder is ready to use.
type Builder struct {
	spans   [2][]span
	input   [2]int
	skipped int
}

// ErrInvalidPrefix is for a prefix or a range that isn't one: a zero netip.Prefix, ends of two
// families, a last address before the first.
var ErrInvalidPrefix = errors.New("lists: invalid prefix")

// ErrMappedIPv6 is for an IPv6 prefix or range that overlaps ::ffff:0:0/96, IPv4's addresses in
// IPv6's notation. Add those as IPv4.
var ErrMappedIPv6 = errors.New("lists: IPv6 entry overlaps the IPv4-mapped range ::ffff:0:0/96")

var mapped = span{u128{0, 0xffff << 32}, u128{0, 0xffff<<32 | 0xffffffff}}

func overlapsMapped(s span) bool { return !s.last.less(mapped.first) && !mapped.last.less(s.first) }

// AddPrefix adds every address of p, whose host bits it ignores. The errors are
// [ErrInvalidPrefix] and [ErrMappedIPv6]; the Builder is then as it was.
func (b *Builder) AddPrefix(p netip.Prefix) error {
	if !p.IsValid() {
		return fmt.Errorf("%w: %v", ErrInvalidPrefix, p)
	}
	f, v := split(p.Addr())
	m := lowMask(f.width() - p.Bits())
	first := v.andNot(m)
	if f == fam6 && overlapsMapped(span{first, first.or(m)}) {
		return fmt.Errorf("%w: %v", ErrMappedIPv6, p)
	}
	b.spans[f] = append(b.spans[f], span{first, first.or(m)})
	b.input[f]++
	return nil
}

// AddRange adds first, last and every address between them, both of one family. Its errors are
// those of [Builder.AddPrefix].
func (b *Builder) AddRange(first, last netip.Addr) error {
	if !first.IsValid() || !last.IsValid() || first.Zone() != "" || last.Zone() != "" {
		return fmt.Errorf("%w: range %v-%v", ErrInvalidPrefix, first, last)
	}
	f1, v1 := split(first)
	f2, v2 := split(last)
	if f1 != f2 || v2.less(v1) {
		return fmt.Errorf("%w: range %v-%v", ErrInvalidPrefix, first, last)
	}
	if f1 == fam6 && overlapsMapped(span{v1, v2}) {
		return fmt.Errorf("%w: range %v-%v", ErrMappedIPv6, first, last)
	}
	b.spans[f1] = append(b.spans[f1], span{v1, v2})
	b.input[f1]++
	return nil
}

// AddSet adds every address of s. In [Stats] each of its prefixes counts as one added.
func (b *Builder) AddSet(s *Set) {
	if s == nil {
		return
	}
	for f := range b.spans {
		b.spans[f] = append(b.spans[f], s.spans[f]...)
		for _, sp := range s.spans[f] {
			b.input[f] += countPrefixes(family(f), sp)
		}
	}
}

// Stats are the numbers of one [Builder.Build].
type Stats struct {
	// Added4 and Added6 count what was added: prefixes and ranges, one each.
	Added4, Added6 int
	// Prefixes4 and Prefixes6 count the set's prefixes, the fewest that cover it.
	Prefixes4, Prefixes6 int
	// Addresses4 counts the set's IPv4 addresses.
	Addresses4 uint64
	// Skipped counts entries of a database that [BuildFile] left out over [ErrMappedIPv6].
	Skipped int
}

// Build returns the set of everything added so far, with overlapping and adjacent ranges
// merged. The Builder stays usable: add more and build again.
func (b *Builder) Build() (*Set, Stats) {
	s := &Set{}
	for f := range b.spans {
		s.spans[f] = merge(family(f), b.spans[f])
	}
	st := Stats{Added4: b.input[fam4], Added6: b.input[fam6], Skipped: b.skipped}
	for _, sp := range s.spans[fam4] {
		st.Prefixes4 += countPrefixes(fam4, sp)
		st.Addresses4 += sp.last.sub(sp.first).lo + 1
	}
	for _, sp := range s.spans[fam6] {
		st.Prefixes6 += countPrefixes(fam6, sp)
	}
	return s, st
}

func merge(f family, in []span) []span {
	spans := slices.Clone(in)
	slices.SortFunc(spans, cmpSpan)
	top := lowMask(f.width())
	out := spans[:0]
	for _, s := range spans {
		if n := len(out); n > 0 {
			cur := &out[n-1]
			// Overlapping or adjacent; nothing follows the top address.
			if cur.last == top || !cur.last.addOne().less(s.first) {
				if cur.last.less(s.last) {
					cur.last = s.last
				}
				continue
			}
		}
		out = append(out, s)
	}
	return slices.Clip(out)
}

// eachPrefix takes at each step the largest aligned block that starts at the
// current address and stays inside s, which gives the minimal prefixes.
func eachPrefix(f family, s span, fn func(first u128, bits int)) {
	w := f.width()
	a := s.first
	for {
		k := min(a.trailingZeros(), w)
		for k > 0 && s.last.less(a.or(lowMask(k))) {
			k--
		}
		last := a.or(lowMask(k))
		fn(a, w-k)
		if last == s.last {
			return
		}
		a = last.addOne()
	}
}

func countPrefixes(f family, s span) int {
	n := 0
	eachPrefix(f, s, func(u128, int) { n++ })
	return n
}

// Set is an immutable set of addresses. Make one with [Builder.Build] or
// [Decode]; a nil *Set is empty.
type Set struct {
	// Sorted, disjoint and never adjacent, so a lookup is one binary search
	// and the set has exactly one representation.
	spans [2][]span
}

// Contains reports whether a is in the set. It ignores a's zone, and looks up an IPv4 address in
// IPv6's notation as IPv4. The zero Addr is in no set.
func (s *Set) Contains(a netip.Addr) bool {
	if s == nil || !a.IsValid() {
		return false
	}
	f, v := fromAddr(a.WithZone(""))
	spans := s.spans[f]
	i := sort.Search(len(spans), func(i int) bool { return !spans[i].last.less(v) })
	return i < len(spans) && !v.less(spans[i].first)
}

// Prefixes returns the fewest prefixes that cover the set, IPv4 first, each family in the order
// of its addresses.
func (s *Set) Prefixes() []netip.Prefix {
	if s == nil {
		return nil
	}
	var out []netip.Prefix
	for f := range s.spans {
		for _, sp := range s.spans[f] {
			eachPrefix(family(f), sp, func(first u128, bits int) {
				out = append(out, netip.PrefixFrom(toAddr(family(f), first), bits))
			})
		}
	}
	return out
}

// Range is the addresses from First to Last, both included.
type Range struct{ First, Last netip.Addr }

// Ranges returns the set as ranges, in the order of [Set.Prefixes]. No two of them touch, so
// there are never more than prefixes: good for a firewall that takes intervals.
func (s *Set) Ranges() []Range {
	if s == nil {
		return nil
	}
	var out []Range
	for f := range s.spans {
		for _, sp := range s.spans[f] {
			out = append(out, Range{toAddr(family(f), sp.first), toAddr(family(f), sp.last)})
		}
	}
	return out
}

// Minus returns the addresses of s that aren't in t.
func (s *Set) Minus(t *Set) *Set {
	out := &Set{}
	if s == nil {
		return out
	}
	for f := range s.spans {
		var cut []span
		if t != nil {
			cut = t.spans[f]
		}
		j := 0
		for _, cur := range s.spans[f] {
			for j < len(cut) && cut[j].last.less(cur.first) {
				j++
			}
			// cut[k] overlaps what is left of cur until one starts past it.
			keep := true
			for k := j; k < len(cut) && !cur.last.less(cut[k].first); k++ {
				if cur.first.less(cut[k].first) {
					out.spans[f] = append(out.spans[f], span{cur.first, cut[k].first.sub(u128{0, 1})})
				}
				if !cut[k].last.less(cur.last) {
					keep = false
					break
				}
				cur.first = cut[k].last.addOne()
			}
			if keep {
				out.spans[f] = append(out.spans[f], cur)
			}
		}
	}
	return out
}

// Intersect returns the addresses that are in both.
func (s *Set) Intersect(t *Set) *Set { return s.Minus(s.Minus(t)) }

// IsEmpty reports whether the set has no address.
func (s *Set) IsEmpty() bool {
	return s == nil || len(s.spans[fam4]) == 0 && len(s.spans[fam6]) == 0
}

// Equal reports whether both have the same addresses.
func (s *Set) Equal(t *Set) bool {
	var a, b [2][]span
	if s != nil {
		a = s.spans
	}
	if t != nil {
		b = t.spans
	}
	return slices.Equal(a[fam4], b[fam4]) && slices.Equal(a[fam6], b[fam6])
}
