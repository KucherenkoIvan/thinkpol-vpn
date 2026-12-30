package telemetry

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	telemetryv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/telemetry/v1"
)

const (
	// maxLinks, maxProblems and maxCode bound a record at both ends. A node with more links
	// leaves out some that aren't down.
	maxLinks    = 256
	maxProblems = 64
	maxCode     = 64
	// MaxSealedSize is the length in bytes of the longest sealed record.
	MaxSealedSize = 64 << 10
	minSealedSize = 256
)

// ErrRecord is what [Open] returns for a record it doesn't take, whatever the reason.
var ErrRecord = errors.New("telemetry: not a record this key can open")

// Record is what a node says of itself at one moment.
type Record struct {
	// Node is who says it.
	Node netmap.NodeID
	// At is when, by the node's clock, to the millisecond.
	At time.Time
	// Links has one for each neighbor, at most 256.
	Links []Link
	// Problems are the codes of what is wrong with the node, at most 64; none is good news.
	Problems []string
}

// Link is the node's link with one neighbor.
type Link struct {
	Neighbor netmap.NodeID
	State    State
	// Since is when it came up or went down; zero where the node doesn't know.
	Since time.Time
	// Transport is how the link goes over the wire, such as "udp"; empty without a link.
	Transport string
	// LastFailure is why the link last failed; empty where it never did.
	LastFailure string
	// Figures are nil in most records: a node adds them while somebody looks.
	Figures *Figures
}

// State is how a link is. Zero is no state, and [Open] refuses it.
type State uint8

const (
	// Up: the neighbor answers.
	Up State = iota + 1
	// Down: it doesn't.
	Down
	// Suspended: closed because nobody has anything to say. Nothing is wrong.
	Suspended
)

// Figures are what a link measures.
type Figures struct {
	RoundTrip time.Duration // to the neighbor and back, at most an hour
	// BytesIn and BytesOut count from when the link last opened: two records give the speed.
	BytesIn, BytesOut uint64
}

// Seal returns the record sealed to app, the admin app's public key; the bytes are other ones
// each time. Of more than 256 links it keeps 256, the ones that are down first, and of more
// than 64 problems the first 64. It doesn't check the rest: [Open] refuses a record
// with a state or a code that isn't one, or with a neighbor twice. A record that is longer than
// [MaxSealedSize] is an error.
func (r Record) Seal(app netmap.NodePublicKey) ([]byte, error) {
	links := slices.Clone(r.Links)
	slices.SortStableFunc(links, func(a, b Link) int {
		return cmp.Compare(downFirst(a), downFirst(b))
	})
	pb := &telemetryv1.Record{Node: r.Node[:], At: millis(r.At), Problems: r.Problems[:min(len(r.Problems), maxProblems)]}
	for _, l := range links[:min(len(links), maxLinks)] {
		pl := &telemetryv1.Link{Neighbor: l.Neighbor[:], State: telemetryv1.LinkState(l.State), Since: millis(l.Since),
			Transport: l.Transport, LastFailure: l.LastFailure}
		if f := l.Figures; f != nil {
			pl.Figures = &telemetryv1.Figures{RoundTrip: uint64(max(f.RoundTrip, 0).Microseconds()), BytesIn: f.BytesIn, BytesOut: f.BytesOut}
		}
		pb.Links = append(pb.Links, pl)
	}
	b, err := proto.Marshal(pb)
	if err != nil {
		return nil, err
	}
	size := minSealedSize
	for size < len(b)+1+box.AnonymousOverhead {
		size *= 2
	}
	if size > MaxSealedSize {
		return nil, fmt.Errorf("telemetry: a record of %d bytes", len(b))
	}
	padded := make([]byte, size-box.AnonymousOverhead)
	padded[copy(padded, b)] = 0x80
	return box.SealAnonymous(nil, padded, (*[32]byte)(&app), rand.Reader)
}

func downFirst(l Link) int {
	if l.State == Down {
		return 0
	}
	return 1
}

// Open opens a sealed record with app, the admin app's private key, and checks its form. node is
// who handed it over: a record that names another is refused.
func Open(app netmap.NodePrivateKey, node netmap.NodeID, sealed []byte) (Record, error) {
	if len(sealed) > MaxSealedSize {
		return Record{}, fmt.Errorf("%w: %d bytes", ErrRecord, len(sealed))
	}
	public := app.Public()
	padded, ok := box.OpenAnonymous(nil, sealed, (*[32]byte)(&public), (*[32]byte)(&app))
	if !ok {
		return Record{}, ErrRecord
	}
	var pb telemetryv1.Record
	b, ok := bytes.CutSuffix(bytes.TrimRight(padded, "\x00"), []byte{0x80})
	if !ok || proto.Unmarshal(b, &pb) != nil {
		return Record{}, ErrRecord
	}
	if !bytes.Equal(pb.GetNode(), node[:]) {
		return Record{}, fmt.Errorf("%w: another node's", ErrRecord)
	}
	if len(pb.GetLinks()) > maxLinks || len(pb.GetProblems()) > maxProblems || !codes(pb.GetProblems()...) {
		return Record{}, fmt.Errorf("%w: its form", ErrRecord)
	}
	r := Record{Node: node, At: instant(pb.GetAt()), Problems: pb.GetProblems()}
	seen := map[netmap.NodeID]bool{node: true}
	for _, pl := range pb.GetLinks() {
		l := Link{State: State(pl.GetState()), Since: instant(pl.GetSince()), Transport: pl.GetTransport(), LastFailure: pl.GetLastFailure()} //nolint:gosec // checked below
		if len(pl.GetNeighbor()) != len(l.Neighbor) || pl.GetState() < telemetryv1.LinkState(Up) || pl.GetState() > telemetryv1.LinkState(Suspended) ||
			!codes(l.Transport, l.LastFailure) {
			return Record{}, fmt.Errorf("%w: a link's form", ErrRecord)
		}
		l.Neighbor = netmap.NodeID(pl.GetNeighbor())
		if seen[l.Neighbor] {
			return Record{}, fmt.Errorf("%w: a neighbor twice, or itself", ErrRecord)
		}
		seen[l.Neighbor] = true
		if f := pl.GetFigures(); f != nil {
			const longest = uint64(time.Hour / time.Microsecond)
			l.Figures = &Figures{RoundTrip: time.Duration(min(f.GetRoundTrip(), longest)) * time.Microsecond, BytesIn: f.GetBytesIn(), BytesOut: f.GetBytesOut()}
		}
		r.Links = append(r.Links, l)
	}
	return r, nil
}

// codes: they may be shown, and are never a sentence of the node's.
func codes(all ...string) bool {
	return !slices.ContainsFunc(all, func(s string) bool {
		return len(s) > maxCode || strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789_-") != ""
	})
}

func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func instant(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}
