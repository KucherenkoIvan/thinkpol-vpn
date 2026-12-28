package blobs

import (
	"encoding/binary"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/telemetry"
)

const (
	// maxKept bounds the records a server keeps together, as sent, and keptFor their age.
	// The newest is kept whatever its size and age: it is how things are now.
	maxKept = 64 << 10
	keptFor = 15 * time.Minute

	// maxRecordsSize is the most that an answer has of them.
	maxRecordsSize = 4 + max(maxKept, telemetry.MaxSealedSize)
)

// records are what a server tells the admin app of itself, sealed (package telemetry),
// oldest first, in memory only.
type records struct {
	kept    []keptRecord
	size    int
	changed chan struct{} // closed, and replaced, at each new one
}

type keptRecord struct {
	sealed []byte
	at     time.Time
}

// KeepRecord has the admin app told sealed, now or when it asks. This package can't read it.
func (s *Service) KeepRecord(sealed []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := &s.records
	r.kept, r.size = append(r.kept, keptRecord{sealed, time.Now()}), r.size+4+len(sealed)
	r.dropOld()
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *records) dropOld() {
	n := 0
	for ; n < len(r.kept)-1 && (r.size > maxKept || time.Since(r.kept[n].at) > keptFor); n++ {
		r.size -= 4 + len(r.kept[n].sealed)
	}
	r.kept = slices.Delete(r.kept, 0, n) // which lets go of their memory
}

// after is all of them for an asker whose newest one isn't here: it has none, it was away
// for long, or this server has restarted.
func (r *records) after(newest [16]byte) (out [][]byte) {
	r.dropOld()
	for _, k := range r.kept {
		if recordID(k.sealed) == newest {
			out = nil
			continue
		}
		out = append(out, k.sealed)
	}
	return out
}

// recordID is the start of the key that a record was sealed with, random for each.
func recordID(sealed []byte) (id [16]byte) {
	copy(id[:], sealed)
	return id
}

func appendRecord(b, sealed []byte) []byte {
	return append(binary.BigEndian.AppendUint32(b, uint32(len(sealed))), sealed...) //nolint:gosec // at most telemetry.MaxSealedSize
}

func cutRecord(b []byte) (sealed, rest []byte, ok bool) {
	if len(b) < 4 {
		return nil, nil, false
	}
	n := binary.BigEndian.Uint32(b)
	if n > telemetry.MaxSealedSize || int(n) > len(b)-4 {
		return nil, nil, false
	}
	return append([]byte(nil), b[4:4+n]...), b[4+n:], true // nil for none
}
