package netmap

import (
	"errors"
	"math/bits"
)

// Padding hides the number of nodes and what each node does (S6): the section
// count and the sections' one shared length are powers of two.
//
// minSectionSize covers the PRD's scale (10 servers, 20 devices) with room to
// spare, so such spaces all look alike; a much larger space moves to a bigger
// bucket, which is the residual leak. The section limits allow more than
// MaxEnvelopeSize, which is the one that binds.
const (
	minSections    = 8
	maxSections    = 1024
	minSectionSize = 8 << 10
	maxSectionSize = 1 << 20
)

func sectionCount(n int) int {
	if n <= minSections {
		return minSections
	}
	return 1 << bits.Len(uint(n-1))
}

// The +1 is room for the 0x80 marker.
func sectionSize(n int) int {
	size := minSectionSize
	for size < n+1 {
		size <<= 1
	}
	return size
}

func isPowerOfTwo(n int) bool { return n > 0 && n&(n-1) == 0 }

// pad is ISO/IEC 7816-4 padding.
func pad(b []byte, size int) []byte {
	out := make([]byte, size)
	copy(out, b)
	out[len(b)] = 0x80
	return out
}

var errBadPadding = errors.New("bad padding")

// unpad runs only on authenticated plaintext, so its timing reveals nothing to
// an attacker.
func unpad(b []byte) ([]byte, error) {
	i := len(b) - 1
	for i >= 0 && b[i] == 0 {
		i--
	}
	if i < 0 || b[i] != 0x80 {
		return nil, errBadPadding
	}
	return b[:i], nil
}
