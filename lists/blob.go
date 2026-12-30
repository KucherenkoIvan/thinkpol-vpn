package lists

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// The package comment has the format. It isn't compressed: compressors' output
// can change between versions, the hash must not.
const (
	blobMagic   = "TPIP"
	blobVersion = 1
)

// ErrMalformedBlob is what [Decode] returns for bytes that aren't the one encoding of a set.
var ErrMalformedBlob = errors.New("lists: malformed blob")

// ErrUnsupportedBlob is what [Decode] returns for a blob of another version of the format.
var ErrUnsupportedBlob = errors.New("lists: unsupported blob version")

// Blob returns the set's one encoding, as the package comment describes it.
func (s *Set) Blob() []byte {
	out := append([]byte(blobMagic), blobVersion)
	var spans [2][]span
	if s != nil {
		spans = s.spans
	}
	for f := range spans {
		n := 0
		for _, sp := range spans[f] {
			n += countPrefixes(family(f), sp)
		}
		out = binary.AppendUvarint(out, uint64(n))
		for _, sp := range spans[f] {
			eachPrefix(family(f), sp, func(first u128, bits int) {
				out = appendPrefix(out, family(f), first, bits)
			})
		}
	}
	return out
}

func appendPrefix(out []byte, f family, first u128, bits int) []byte {
	out = append(out, byte(bits))
	var full [16]byte
	binary.BigEndian.PutUint64(full[:8], first.hi)
	binary.BigEndian.PutUint64(full[8:], first.lo)
	addr := full[:]
	if f == fam4 {
		addr = full[12:]
	}
	return append(out, addr[:(bits+7)/8]...)
}

// Decode reads what [Set.Blob] made. It refuses every other encoding of the same set, so a
// decoded set encodes back to the same bytes. It is safe on bytes from a stranger.
func Decode(blob []byte) (*Set, error) {
	rest, ok := bytes.CutPrefix(blob, []byte(blobMagic))
	if !ok || len(rest) == 0 {
		return nil, fmt.Errorf("%w: no header", ErrMalformedBlob)
	}
	if rest[0] != blobVersion {
		return nil, fmt.Errorf("%w %d", ErrUnsupportedBlob, rest[0])
	}
	rest = rest[1:]
	var b Builder
	for f := range b.spans {
		n, k := binary.Uvarint(rest)
		// Every prefix but a /0 takes two bytes or more, and a /0 can only
		// be alone, which bounds the count and the allocation.
		if k <= 0 || n > uint64(len(rest)-k)/2+1 {
			return nil, fmt.Errorf("%w: bad prefix count", ErrMalformedBlob)
		}
		rest = rest[k:]
		b.spans[f] = make([]span, 0, n)
		w := family(f).width()
		for range n {
			if len(rest) == 0 || int(rest[0]) > w {
				return nil, fmt.Errorf("%w: bad prefix length", ErrMalformedBlob)
			}
			bits := int(rest[0])
			size := (bits + 7) / 8
			if len(rest) < 1+size {
				return nil, fmt.Errorf("%w: truncated", ErrMalformedBlob)
			}
			var full [16]byte
			if family(f) == fam4 {
				copy(full[12:], rest[1:1+size])
			} else {
				copy(full[:], rest[1:1+size])
			}
			rest = rest[1+size:]
			v := u128{binary.BigEndian.Uint64(full[:8]), binary.BigEndian.Uint64(full[8:])}
			sp := span{v, v.or(lowMask(w - bits))}
			// Ascending and disjoint as we go, so memory grows only with
			// prefixes that could be part of a canonical set.
			if k := len(b.spans[f]); k > 0 && !b.spans[f][k-1].last.less(sp.first) {
				return nil, fmt.Errorf("%w: prefixes not ascending", ErrMalformedBlob)
			}
			if family(f) == fam6 && overlapsMapped(sp) {
				return nil, fmt.Errorf("%w: IPv6 prefix in ::ffff:0:0/96", ErrMalformedBlob)
			}
			b.spans[f] = append(b.spans[f], sp)
		}
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("%w: trailing bytes", ErrMalformedBlob)
	}
	// Re-encoding rejects overlapping or mergeable prefixes, host bits and
	// overlong varints without a rule for each.
	s, _ := b.Build()
	if !bytes.Equal(s.Blob(), blob) {
		return nil, fmt.Errorf("%w: not canonical", ErrMalformedBlob)
	}
	return s, nil
}
