package reality

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"slices"
	"strconv"
	"testing"
	"testing/iotest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
)

// coalescing is a transport with its option coalesce on, set as an
// operator's options are.
func coalescing(t testing.TB, o Options) *Transport {
	t.Helper()
	tr := newTransport(o)
	if err := tr.Configure(json.RawMessage(`{"coalesce":true}`)); err != nil {
		t.Fatal(err)
	}
	return tr
}

// records is a link's TLS connection that keeps the plaintext of every
// record: one write of at most maxPlaintext is one record.
type records struct {
	net.Conn
	got  [][]byte
	fail error
}

func (r *records) Write(p []byte) (int, error) {
	if r.fail != nil {
		return 0, r.fail
	}
	r.got = append(r.got, bytes.Clone(p))
	return len(p), nil
}

func (r *records) Close() error                     { return nil }
func (r *records) SetWriteDeadline(time.Time) error { return nil }

// sizes are the records' sizes on the wire.
func (r *records) sizes() []int {
	var out []int
	for _, p := range r.got {
		out = append(out, len(p)+recordOverhead)
	}
	return out
}

// recorded is a coalescing link over records, its path written at rate.
func recorded(t testing.TB, s transport.Shaping, rate uint64) (*link, *records) {
	t.Helper()
	r := &records{}
	l := coalescing(t, Options{}).newLink(r, r, s, unsentBound{}, nil)
	if rate > 0 {
		observe(t, l, rate)
	}
	return l, r
}

func observe(t testing.TB, l *link, rate uint64) {
	t.Helper()
	// The window's highest is far off: the cap isn't its.
	if _, err := l.ObservePath(transport.PathView{CurrentRate: rate, SendRate: 1 << 30}); err != nil {
		t.Fatal(err)
	}
}

// hand gives l packets of the sizes as one run, the last with none behind
// it, and returns how often a record reached the cap.
func hand(t testing.TB, l *link, sizes ...int) (capped int) {
	t.Helper()
	held := 0
	for i, n := range sizes {
		h, c, err := l.WriteFrame(make([]byte, n), i < len(sizes)-1)
		if err != nil {
			t.Fatal(err)
		}
		held = h
		if c {
			capped++
		}
	}
	if held != 0 {
		t.Fatalf("%d of %d frames reported held after the last", held, len(sizes))
	}
	return capped
}

// fullPacket is the packet of a full packet's frame.
const fullPacket = fullFrame - frameHeader

const mbit = 1_000_000 / 8

func fullPackets(n int) []int { return slices.Repeat([]int{fullPacket}, n) }

func TestConformanceCoalescing(t *testing.T) {
	tr := coalescing(t, Options{})
	for name, s := range map[string]transport.Shaping{"plain": {}, "random": shapings["random"], "buckets": shapings["buckets"]} {
		t.Run(name, func(t *testing.T) { transporttest.Run(t, harness(t, tr, s)) })
	}
}

// The cap is what the link sends in 5 ms: full records from 26.2 Mbit/s,
// whole full packets' frames below, at least one, and one before a rate.
func TestRecordCap(t *testing.T) {
	for _, c := range []struct {
		rate uint64
		want int
	}{
		{0, 1}, {2 * mbit, 1}, {571_999, 1}, {572_000, 2}, {5 * mbit, 2}, {857_999, 2}, {858_000, 3},
		{3_146_000, 11}, {3_276_799, 11}, {3_276_800, 0}, {100 * mbit, 0}, {1 << 40, 0},
	} {
		if got := recordCap(c.rate); got != c.want {
			t.Errorf("recordCap(%d) = %d, want %d", c.rate, got, c.want)
		}
	}
}

// A run of full packets is written as records of the cap: one packet's on
// a new link, the cap's whole frames on a slow one, and full records with
// frames straddling on a fast one. What is left goes out with the last.
func TestARunIsWrittenInRecordsOfTheCap(t *testing.T) {
	for _, c := range []struct {
		name  string
		rate  uint64
		n     int
		want  []int
		atCap int
	}{
		{"before a rate", 0, 3, []int{1452, 1452, 1452}, 3},
		{"2 Mbit/s", 2 * mbit, 3, []int{1452, 1452, 1452}, 3},
		{"5 Mbit/s", 5 * mbit, 5, []int{2882, 2882, 1452}, 2},
		{"20 Mbit/s", 20 * mbit, 10, []int{1452 + 7*fullFrame, 2882}, 1},
		{"30 Mbit/s", 30 * mbit, 24, []int{16406, 16406, 24*fullFrame - 2*maxPlaintext + recordOverhead}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, r := recorded(t, transport.Shaping{}, c.rate)
			atCap := hand(t, l, fullPackets(c.n)...)
			if got := r.sizes(); !slices.Equal(got, c.want) || atCap != c.atCap {
				t.Errorf("records of %v bytes, %d at the cap; want %v, %d", got, atCap, c.want, c.atCap)
			}
			d := l.Diag()
			if d["records_out"] != strconv.Itoa(len(c.want)) || d["records_at_cap"] != strconv.Itoa(c.atCap) {
				t.Errorf("diag %v, want %d records out, %d at the cap", d, len(c.want), c.atCap)
			}
		})
	}
}

// A frame straddling two records is held until the second is written.
func TestAStraddlingFrameIsHeldUntilItsLastByte(t *testing.T) {
	l, _ := recorded(t, transport.Shaping{}, 100*mbit)
	var got []int
	for i := range 13 {
		n, _, err := l.WriteFrame(make([]byte, fullPacket), i < 12)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, n)
	}
	// 12 frames are 17,160 bytes: the twelfth ends in the second record.
	if want := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 1, 0}; !slices.Equal(got, want) {
		t.Errorf("frames reported held %v, want %v", got, want)
	}
}

// wholeFrames reports whether a record's plaintext is whole frames: read
// alone, it ends between two.
func wholeFrames(p []byte) bool {
	r := bufio.NewReader(bytes.NewReader(p))
	for {
		if _, err := readPacket(r, make([]byte, transport.MaxPacketSize)); err != nil {
			return err == io.EOF
		}
	}
}

// Below a full record no record splits a frame, whatever the packets'
// sizes, and none is more than the cap's frames or a full record.
func TestACappedRecordHoldsWholeFrames(t *testing.T) {
	for _, rate := range []uint64{2 * mbit, 5 * mbit, 12 * mbit, 25 * mbit} {
		l, r := recorded(t, transport.Shaping{}, rate)
		rng := rand.New(rand.NewPCG(1, rate))
		var sizes []int
		for range 400 {
			n := 1 + rng.IntN(fullPacket)
			if rng.IntN(8) == 0 {
				n = transport.MaxPacketSize - rng.IntN(100)
			}
			sizes = append(sizes, n)
		}
		hand(t, l, sizes...)
		for i, p := range r.got {
			if !wholeFrames(p) {
				t.Fatalf("at %d B/s record %d of %d bytes ends inside a frame", rate, i, len(p))
			}
			if len(p) > maxPlaintext {
				t.Fatalf("at %d B/s record %d has %d bytes of plaintext", rate, i, len(p))
			}
		}
	}
}

// A cap that changes while frames are held binds from the next frame.
func TestTheCapChangesUnderAHeldRecord(t *testing.T) {
	l, r := recorded(t, transport.Shaping{}, 100*mbit)
	write := func(more bool) {
		t.Helper()
		if _, _, err := l.WriteFrame(make([]byte, fullPacket), more); err != nil {
			t.Fatal(err)
		}
	}
	for range 5 {
		write(true)
	}
	observe(t, l, 5*mbit)
	for range 3 {
		write(true)
	}
	observe(t, l, 100*mbit)
	write(false)
	if got, want := r.sizes(), []int{1452 + 5*fullFrame, 2882, 1452}; !slices.Equal(got, want) {
		t.Errorf("records of %v bytes, want %v", got, want)
	}
}

// Padding is per record: three small frames make one MinRecord record or
// one bucket's, and a full record has none. Random padding is at most what
// fills the record.
func TestARecordIsPaddedOnce(t *testing.T) {
	l, r := recorded(t, transport.Shaping{}, 100*mbit)
	hand(t, l, 40, 40, 40)
	if got := r.sizes(); !slices.Equal(got, []int{MinRecord}) {
		t.Errorf("three small frames: records of %v bytes, want one of %d", got, MinRecord)
	}
	l, r = recorded(t, transport.Shaping{Padding: transporttest.Buckets(1024, 4096)}, 100*mbit)
	hand(t, l, 40, 40, 40)
	hand(t, l, fullPacket, 40)
	if got := r.sizes(); !slices.Equal(got, []int{1024, 4096}) {
		t.Errorf("in buckets: records of %v bytes, want 1024 and 4096", got)
	}

	random := transport.Shaping{Padding: transport.Padding{Mode: transport.PadRandom, Min: MaxRandomPadding, Max: MaxRandomPadding}}
	l, r = recorded(t, random, 100*mbit)
	hand(t, l, 40, 40)
	hand(t, l, append(fullPackets(11), 40)...) // what is left of a full record
	hand(t, l, fullPackets(12)...)
	small := 2*(frameHeader+40) + MaxRandomPadding + recordOverhead
	tail := 12*fullFrame - maxPlaintext + MaxRandomPadding + recordOverhead
	if got, want := r.sizes(), []int{small, 16406, 16406, tail}; !slices.Equal(got, want) {
		t.Errorf("with random padding: records of %v bytes, want %v", got, want)
	}
}

// A map that pads to buckets has every record in one, however fast the
// link: a record takes the whole frames its largest bucket holds, and one
// that took them reached the cap. A frame longer than that is alone in its
// record, as without coalescing. The buckets are those of netmap's fixture.
func TestARecordStaysWithinTheLargestBucket(t *testing.T) {
	fixture := transport.Shaping{Padding: transporttest.Buckets(128, 256, 512, 1024, 1452)}
	for _, rate := range []uint64{0, 5 * mbit, 20 * mbit, 100 * mbit} {
		l, r := recorded(t, fixture, rate)
		hand(t, l, fullPacket, 40, 700, 700, fullPacket, 40, 40, fullPacket)
		for _, n := range r.sizes() {
			if !slices.Contains(fixture.Padding.Buckets[:], uint16(n)) {
				t.Errorf("at %d B/s a record of %d bytes, in no bucket: %v", rate, n, r.sizes())
				break
			}
		}
	}
	l, r := recorded(t, fixture, 100*mbit)
	atCap := hand(t, l, 40, 700, 700, 40, fullPacket+1, 40)
	if got, want := r.sizes(), []int{1024, 1024, fullPacket + 1 + Overhead, 128}; !slices.Equal(got, want) || atCap != 3 {
		t.Errorf("records of %v bytes, %d at the cap; want %v, 3", got, atCap, want)
	}
	// The largest bucket is a full record: frames straddle as ever.
	l, r = recorded(t, transport.Shaping{Padding: transporttest.Buckets(512, maxUnit)}, 100*mbit)
	hand(t, l, fullPackets(24)...)
	if got, want := r.sizes(), []int{maxUnit, maxUnit, maxUnit}; !slices.Equal(got, want) {
		t.Errorf("with a full record's bucket: records of %v bytes, want %v", got, want)
	}
}

// The script TestWithCoalesceOffTheWireIsAsBefore compares with master's
// is one coalescing changes: its bursts go out as full records. With the
// option off, the path's rate changes nothing.
func TestCoalescingChangesTheScriptsWire(t *testing.T) {
	fast := func(l *link) { observe(t, l, 100*mbit) }
	on := writesUnderLoad(t, coalescing(t, Options{}), fast)
	full := 0
	for _, n := range sizesOf(on) {
		if n == maxUnit {
			full++
		}
	}
	// Three bursts of about 57 kB.
	if len(on) > 70 || full != 9 {
		t.Errorf("coalescing: %d records, %d full, want at most 70 and 9; their sizes:\n%v", len(on), full, sizesOf(on))
	}
	off := newTransport(Options{})
	if err := off.Configure(json.RawMessage(`{"coalesce":false}`)); err != nil {
		t.Fatal(err)
	}
	if got := hashOf(writesUnderLoad(t, off, fast)); got != mastersWrites {
		t.Error("with the option off, a fast path changes what the link writes")
	}
}

// The meter counts what records carry: each packet once, with the record
// its last byte is in, and headers as neither packets nor padding.
func TestTheMeterCountsRecords(t *testing.T) {
	var m transport.SendMeter
	r := &records{}
	tr := coalescing(t, Options{})
	tr.sent = &m
	l := tr.newLink(r, r, transport.Shaping{}, unsentBound{}, nil)
	observe(t, l, 100*mbit)
	hand(t, l, fullPackets(24)...)
	hand(t, l, 40, 40)
	wire := 0
	for _, n := range r.sizes() {
		wire += n
	}
	s := m.Stats()
	want := transport.SendStats{Units: 4, Packets: 26, PacketBytes: 24*fullPacket + 80, WireBytes: uint64(wire), PaddingBytes: MinRecord - recordOverhead - 2*42}
	if s != want {
		t.Errorf("meter %+v, want %+v", s, want)
	}
}

// WritePacket writes what is held first; the next call reports it.
func TestWritePacketFlushesWhatIsHeld(t *testing.T) {
	l, r := recorded(t, transport.Shaping{}, 100*mbit)
	if n, _, err := l.WriteFrame([]byte("held"), true); n != 1 || err != nil {
		t.Fatalf("%d held, %v", n, err)
	}
	if err := l.WritePacket([]byte("packet")); err != nil {
		t.Fatal(err)
	}
	n, capped, err := l.WriteFrame(nil, false)
	if n != 0 || capped || err != nil || len(r.got) != 2 {
		t.Errorf("%d held, capped %v, %v, %d records; want 0, false, none, 2", n, capped, err, len(r.got))
	}
}

// A connection that fails, or a link closed, while frames are held ends
// in net.ErrClosed, with nothing more written.
func TestAFailedLinkLosesWhatItHolds(t *testing.T) {
	for name, fail := range map[string]func(*link, *records){
		"a failed write": func(_ *link, r *records) { r.fail = errors.New("reset") },
		"a closed link":  func(l *link, _ *records) { _ = l.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			l, r := recorded(t, transport.Shaping{}, 100*mbit)
			if _, _, err := l.WriteFrame([]byte("held"), true); err != nil {
				t.Fatal(err)
			}
			fail(l, r)
			for range 2 {
				if _, _, err := l.WriteFrame(nil, false); !errors.Is(err, net.ErrClosed) {
					t.Errorf("%v, want net.ErrClosed", err)
				}
			}
			if !l.isClosed() || len(r.got) != 0 {
				t.Errorf("closed %v, %d records", l.isClosed(), len(r.got))
			}
		})
	}
}

// A full record is one TLS record on a real connection, both ways.
func TestAFullRecordIsOneOnTheWire(t *testing.T) {
	tr := coalescing(t, Options{})
	k := newKeys(t)
	id, _ := shortIDs()
	l := listenFor(t, tr, k, 0, peerLink(id))
	tp := newTap(t, l.Addr().String())
	client, err := dial(t, tr, tp.addr(), k, id)
	if err != nil {
		t.Fatal(err)
	}
	server, _ := accept(t, l)
	for _, way := range []struct {
		name     string
		from, to transport.Link
		stream   func() []byte
	}{
		{"dialer", client, server, func() []byte { return tp.captured()[0] }},
		{"listener", server, client, func() []byte { return tp.answered()[0] }},
	} {
		observe(t, way.from.(*link), 100*mbit)
		hand(t, way.from.(*link), fullPackets(24)...)
		for range 24 {
			if n, err := way.to.ReadPacket(make([]byte, fullPacket)); n != fullPacket || err != nil {
				t.Fatalf("%s: read %d, %v", way.name, n, err)
			}
		}
		want := []int{16406, 16406, 24*fullFrame - 2*maxPlaintext + recordOverhead}
		if got := appDataRecords(way.stream()); len(got) < 3 || !slices.Equal(got[len(got)-3:], want) {
			t.Errorf("%s: records of %v bytes, want the last %v", way.name, got, want)
		}
	}
}

// FuzzReadPacketAcrossRecords: whatever the packets, the cap, the padding
// and where records are cut, the far end reads the same packets, also when
// its reads split headers.
func FuzzReadPacketAcrossRecords(f *testing.F) {
	f.Add([]byte{1, 0, 200, 1, 1, 255, 0, 2, 2, 148, 5, 0}, uint64(0), uint8(0))
	f.Add(bytes.Repeat([]byte{5, 148, 1}, 30), uint64(100*mbit), uint8(1))
	f.Add(bytes.Repeat([]byte{5, 148, 1}, 30), uint64(12*mbit), uint8(2))
	// A frame's header split between two full records: 16,383 bytes of
	// frames first.
	f.Add([]byte{31, 254, 1, 31, 253, 1, 0, 7, 1, 0, 7, 0}, uint64(100*mbit), uint8(0))
	shapes := []transport.Shaping{{}, shapings["buckets"], shapings["random"]}
	f.Fuzz(func(t *testing.T, ops []byte, rate uint64, shape uint8) {
		l, rec := recorded(t, shapes[int(shape)%len(shapes)], rate)
		var sent [][]byte
		for ; len(ops) >= 3 && len(sent) < 200; ops = ops[3:] {
			p := bytes.Repeat([]byte{byte(len(sent)) + 1}, 1+int(binary.BigEndian.Uint16(ops))%transport.MaxPacketSize)
			sent = append(sent, p)
			if ops[2]&4 != 0 {
				if err := l.WritePacket(p); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if _, _, err := l.WriteFrame(p, ops[2]&1 != 0); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := l.WriteFrame(nil, false); err != nil {
			t.Fatal(err)
		}
		for i, p := range rec.got {
			if len(p) > maxPlaintext || len(p) == 0 {
				t.Fatalf("record %d has %d bytes of plaintext", i, len(p))
			}
		}
		stream := bytes.Join(rec.got, nil)
		for name, r := range map[string]*bufio.Reader{
			"whole":     bufio.NewReaderSize(bytes.NewReader(stream), maxPlaintext),
			"by a byte": bufio.NewReaderSize(iotest.OneByteReader(bytes.NewReader(stream)), maxPlaintext),
		} {
			buf := make([]byte, transport.MaxPacketSize)
			for i, want := range sent {
				n, err := readPacket(r, buf)
				if err != nil || !bytes.Equal(buf[:n], want) {
					t.Fatalf("%s: packet %d of %d bytes: read %d, %v", name, i, len(want), n, err)
				}
			}
			if _, err := readPacket(r, buf); err == nil {
				t.Fatalf("%s: a packet nobody sent", name)
			}
		}
	})
}

// Holding frames and writing records of them allocates nothing once the
// held buffer has grown.
func TestWritingFramesAllocatesNothing(t *testing.T) {
	c := newFarEnd()
	l := coalescing(t, Options{}).newLink(c, c, transport.Shaping{}, unsentBound{}, nil)
	observe(t, l, 100*mbit)
	p := make([]byte, fullPacket)
	run := func() {
		for i := range 40 {
			if _, _, err := l.WriteFrame(p, i < 39); err != nil {
				t.Fatal(err)
			}
		}
	}
	run()
	if n := testing.AllocsPerRun(100, run); n != 0 {
		t.Errorf("%v allocations in a run of 40 frames, want none", n)
	}
}

func BenchmarkWriterCoalescing(b *testing.B) {
	benchmarkWriter(b, coalescing(b, Options{}), func(l *link) { observe(b, l, 100*mbit) })
}
