package telemetry

import (
	"crypto/rand"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	telemetryv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/telemetry/v1"
)

var node = netmap.NodeID{1}

func sample() Record {
	at := time.UnixMilli(1_800_000_000_123)
	return Record{Node: node, At: at, Problems: []string{"apply_failed", "links_refused"}, Links: []Link{
		{Neighbor: netmap.NodeID{2}, State: Down, Since: at.Add(-time.Minute), LastFailure: "no_answer"},
		{Neighbor: netmap.NodeID{3}, State: Up, Since: at.Add(-time.Hour), Transport: "udp", Figures: &Figures{RoundTrip: 12345 * time.Microsecond, BytesIn: 1 << 40, BytesOut: 7}},
		{Neighbor: netmap.NodeID{4}, State: Suspended},
	}}
}

func TestOnlyTheAppReadsARecord(t *testing.T) {
	app := netmap.GenerateNodeKey()
	want := sample()
	sealed, err := want.Seal(app.Public())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Open(app, node, sealed); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("opened %+v, %v; want %+v", got, err, want)
	}
	if strings.Contains(string(sealed), "links_refused") {
		t.Error("the sealed record shows a problem")
	}
	changed := append([]byte(nil), sealed...)
	changed[len(changed)-1] ^= 1
	for name, open := range map[string]func() (Record, error){
		"another member's key":        func() (Record, error) { return Open(netmap.GenerateNodeKey(), node, sealed) },
		"from a node that repeats it": func() (Record, error) { return Open(app, netmap.NodeID{2}, sealed) },
		"changed on the way":          func() (Record, error) { return Open(app, node, changed) },
		"nothing":                     func() (Record, error) { return Open(app, node, nil) },
		"longer than a record may be": func() (Record, error) { return Open(app, node, make([]byte, MaxSealedSize+1)) },
	} {
		if r, err := open(); !errors.Is(err, ErrRecord) || !reflect.DeepEqual(r, Record{}) {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
	}
}

// The largest record a node can make is sealed, and still opens; what is left out of it
// isn't down.
func TestARecordIsBounded(t *testing.T) {
	app := netmap.GenerateNodeKey()
	r := Record{Node: node, At: time.Now()}
	long := strings.Repeat("a", maxCode)
	for i := range 1000 {
		l := Link{Neighbor: netmap.NodeID{2, byte(i >> 8), byte(i)}, State: Up, Since: r.At, Transport: long, LastFailure: long, Figures: &Figures{time.Hour, 1 << 63, 1 << 63}}
		if i >= 900 {
			l.State = Down
		}
		r.Links, r.Problems = append(r.Links, l), append(r.Problems, long)
	}
	sealed, err := r.Seal(app.Public())
	if err != nil || len(sealed) > MaxSealedSize {
		t.Fatalf("%d bytes, %v", len(sealed), err)
	}
	got, err := Open(app, node, sealed)
	if err != nil {
		t.Fatal(err)
	}
	down := 0
	for _, l := range got.Links {
		if l.State == Down {
			down++
		}
	}
	if down != 100 || len(got.Links) != maxLinks || len(got.Problems) != maxProblems {
		t.Errorf("%d links, %d of them down, %d problems", len(got.Links), down, len(got.Problems))
	}
}

func TestALengthTellsLittle(t *testing.T) {
	app := netmap.GenerateNodeKey().Public()
	r := sample()
	a, errA := r.Seal(app)
	r.Links, r.Problems = r.Links[1:], nil
	b, errB := r.Seal(app)
	if errA != nil || errB != nil || len(a) != len(b) {
		t.Errorf("%d and %d bytes; %v, %v", len(a), len(b), errA, errB)
	}
}

// What a member's node says is checked before anybody shows it.
func TestOpenRefusesARecordOfAnotherForm(t *testing.T) {
	app := netmap.GenerateNodeKey()
	public := app.Public()
	seal := func(b []byte) []byte {
		sealed, err := box.SealAnonymous(nil, append(b, 0x80, 0, 0), (*[32]byte)(&public), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return sealed
	}
	link := func(edit func(*telemetryv1.Link)) func(*telemetryv1.Record) {
		return func(r *telemetryv1.Record) { edit(r.Links[0]) }
	}
	other := &telemetryv1.Link{Neighbor: []byte{2, 0, 0, 0, 0, 0, 0, 0}, State: telemetryv1.LinkState(Up)}
	for name, tc := range map[string]struct {
		edit func(*telemetryv1.Record)
		ok   bool
	}{
		"good":                 {func(*telemetryv1.Record) {}, true},
		"no node":              {func(r *telemetryv1.Record) { r.Node = nil }, false},
		"a problem in words":   {func(r *telemetryv1.Record) { r.Problems = []string{"Call this number"} }, false},
		"a long problem":       {func(r *telemetryv1.Record) { r.Problems = []string{strings.Repeat("a", maxCode+1)} }, false},
		"many problems":        {func(r *telemetryv1.Record) { r.Problems = make([]string, maxProblems+1) }, false},
		"many links":           {func(r *telemetryv1.Record) { r.Links = make([]*telemetryv1.Link, maxLinks+1) }, false},
		"a neighbor twice":     {func(r *telemetryv1.Record) { r.Links = append(r.Links, other) }, false},
		"itself":               {link(func(l *telemetryv1.Link) { l.Neighbor = node[:] }), false},
		"a short neighbor":     {link(func(l *telemetryv1.Link) { l.Neighbor = l.Neighbor[:7] }), false},
		"no state":             {link(func(l *telemetryv1.Link) { l.State = 0 }), false},
		"another state":        {link(func(l *telemetryv1.Link) { l.State = 4 }), false},
		"a state that wraps":   {link(func(l *telemetryv1.Link) { l.State = 257 }), false},
		"a transport in words": {link(func(l *telemetryv1.Link) { l.Transport = "<b>udp</b>" }), false},
		"a failure in words":   {link(func(l *telemetryv1.Link) { l.LastFailure = "no answer" }), false},
	} {
		pb := &telemetryv1.Record{Node: node[:], Links: []*telemetryv1.Link{proto.Clone(other).(*telemetryv1.Link)}}
		tc.edit(pb)
		b, err := proto.Marshal(pb)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Open(app, node, seal(b)); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, b := range map[string][]byte{"rubbish": []byte("rubbish"), "nothing": nil} {
		if _, err := Open(app, node, seal(b)); err == nil {
			t.Errorf("%s was opened", name)
		}
	}
}
