package logring

import (
	"bytes"
	"strings"
	"sync"
)

// Ring is a bounded in-memory log, safe for concurrent use. Dropping the
// oldest line only advances head, so a flood of lines is amortised O(1) per line.
type Ring struct {
	mu      sync.Mutex
	max     int      // bytes of live lines kept, newlines included
	lines   []string // live range is [head:]
	head    int
	size    int
	partial []byte // an unfinished last line, not yet counted in size
	dropped uint64
}

// MaxLine bounds one line; the rest continues on the next line, so a writer
// without newlines can't grow the ring past its size.
const MaxLine = 4096

func New(maxBytes int) *Ring {
	return &Ring{max: max(maxBytes, MaxLine)}
}

func (r *Ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			room := MaxLine - len(r.partial)
			if len(p) < room {
				r.partial = append(r.partial, p...)
				break
			}
			r.partial = append(r.partial, p[:room]...)
			p = p[room:]
			r.flushPartial()
			continue
		}
		line := p[:i]
		p = p[i+1:]
		for len(r.partial)+len(line) > MaxLine {
			room := MaxLine - len(r.partial)
			r.partial = append(r.partial, line[:room]...)
			line = line[room:]
			r.flushPartial()
		}
		r.partial = append(r.partial, line...)
		r.flushPartial()
	}
	return n, nil
}

func (r *Ring) flushPartial() {
	r.push(string(r.partial))
	r.partial = r.partial[:0]
}

func (r *Ring) push(line string) {
	r.lines = append(r.lines, line)
	r.size += len(line) + 1
	for r.size > r.max && r.head < len(r.lines)-1 {
		r.size -= len(r.lines[r.head]) + 1
		r.lines[r.head] = ""
		r.head++
		r.dropped++
	}
	if r.head > len(r.lines)-r.head {
		r.lines = append(r.lines[:0], r.lines[r.head:]...)
		r.head = 0
	}
}

func (r *Ring) Lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	live := r.lines[r.head:]
	out := make([]string, len(live), len(live)+1)
	copy(out, live)
	if len(r.partial) > 0 {
		out = append(out, string(r.partial))
	}
	return out
}

func (r *Ring) String() string { return strings.Join(r.Lines(), "\n") }

func (r *Ring) Dropped() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dropped
}

// Since returns the finished lines from the seq'th line ever written on
// (seq 0 is the first), the seq to pass to the next call, and how many lines
// were dropped before they were read.
func (r *Ring) Since(seq uint64) (lines []string, next, missed uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	oldest := r.dropped
	end := oldest + uint64(len(r.lines)-r.head)
	if seq < oldest {
		missed, seq = oldest-seq, oldest
	}
	if seq >= end {
		return nil, end, missed
	}
	live := r.lines[r.head+int(seq-oldest):]
	return append([]string(nil), live...), end, missed
}
