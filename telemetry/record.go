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
	// MaxSealedSize is the longest sealed record.
	MaxSealedSize = 64 << 10
	minSealedSize = 256
)

var ErrRecord = errors.New("telemetry: not a record this key can open")

type Record struct {
	// Node is who says it.
	Node netmap.NodeID
	// At is by the node's clock, as is every time here.
	At       time.Time
	Links    []Link
	Problems []string
}

// Link is the node's with one neighbor.
type Link struct {
	Neighbor netmap.NodeID
	State    State
	// Since is when it came up or went down; zero where the node doesn't know.
	Since time.Time
	// Transport is empty without a link.
	Transport string
	// LastFailure is a code; empty where none failed.
	LastFailure string
	// Figures are only in a record made for somebody who is looking.
	Figures *Figures
}

type State uint8

const (
	Up State = iota + 1
	Down
	// Suspended: closed because nobody has anything to say. Nothing is wrong.
	Suspended
)

type Figures struct {
	RoundTrip time.Duration
	// Bytes are since the link in use opened: two records give the speed.
	BytesIn, BytesOut uint64
}

// Seal pads to a power of two, so the length says little about how much is wrong.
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

// Open opens a record that node handed over, and refuses one that another node made. What
// the node says is checked for its form alone.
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
