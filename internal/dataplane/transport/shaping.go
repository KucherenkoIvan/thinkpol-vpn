package transport

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/shaping"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

var (
	// ErrInvalidShaping: the settings make no sense on any transport.
	ErrInvalidShaping = shaping.ErrInvalid
	// ErrUnsupportedShaping: the transport can't honour the settings. It refuses
	// the link rather than shaping less than asked.
	ErrUnsupportedShaping = shaping.ErrUnsupported
	// ErrSettingsRefused: the table changed a live link's settings or shaping to
	// something the transport refuses; the credential is still in the table.
	ErrSettingsRefused = errors.New("transport: new link settings refused")
)

// Shaping is how one end of a link shapes the units it puts on the wire
// (datagrams, records). Receivers undo any shaping from the wire format alone, so
// the ends never negotiate and need not agree. The map encodes it as
// thinkpol.transport.v1.Shaping, whose rules live in package internal/shaping.
//
// An adapter refuses a link that asks for a setting it doesn't implement
// ([ErrUnsupportedShaping]). Padding and cover units are inside the transport's
// encryption, so shaping never weakens its authentication or replay protection.
type Shaping struct {
	Padding Padding
	// BatchWindow is how long the sender may hold a packet to send it with the
	// next ones in one unit.
	BatchWindow time.Duration
	// Jitter is the most a unit is delayed, uniformly at random per unit.
	Jitter time.Duration
	// CoverInterval is about how often an idle link sends a unit that carries no
	// packet.
	CoverInterval time.Duration
}

type PaddingMode uint8

const (
	PadNone PaddingMode = iota
	// PadToBuckets grows each unit to the smallest bucket that holds it; larger
	// units go as they are.
	PadToBuckets
	// PadRandom adds a uniformly random number of bytes in [Min, Max].
	PadRandom
)

// Limits that hold for every transport; adapters may be stricter.
const (
	MaxBuckets = shaping.MaxBuckets
	// More would stall the TCP connections inside the tunnel.
	MaxShapingDelay  = shaping.MaxDelay
	MinCoverInterval = shaping.MinCoverInterval
	MaxCoverInterval = shaping.MaxCoverInterval
)

// Padding sizes are of the unit on the wire: the UDP payload, or the record a
// stream transport writes.
type Padding struct {
	Mode PaddingMode
	// Buckets are strictly ascending; the entries after the last are zero.
	Buckets  [MaxBuckets]uint16
	Min, Max uint16
}

func (p Padding) Size(size int) int {
	switch p.Mode {
	case PadToBuckets:
		for _, b := range p.Buckets {
			if b == 0 {
				break
			}
			if int(b) >= size {
				return int(b)
			}
		}
	case PadRandom:
		// math/rand/v2's global source is ChaCha8, seeded from the OS: an observer
		// can't predict it, which is all a padding length needs, and it costs no
		// system call per packet.
		return size + int(p.Min) + rand.IntN(int(p.Max-p.Min)+1) //nolint:gosec // see above
	}
	return size
}

// Growth is the most padding adds to a unit, buckets aside.
func (p Padding) Growth() int {
	if p.Mode == PadRandom {
		return int(p.Max)
	}
	return 0
}

// ceiling is the largest unit whose padded size is still at most maxUnit, as
// far as buckets go.
func (p Padding) ceiling(maxUnit int) int {
	if p.Mode != PadToBuckets {
		return maxUnit
	}
	below, above := 0, false
	for _, b := range p.Buckets {
		switch {
		case b == 0:
		case int(b) <= maxUnit:
			below = int(b)
		default:
			above = true
		}
	}
	if !above {
		return maxUnit
	}
	return below
}

// MaxPacket is the largest packet a link of t with shaping s sends in units of at
// most maxUnit bytes: for a datagram transport, the path's MTU less the IP and
// UDP headers. It is 0 when s pads every packet past maxUnit.
//
// Overhead(s) alone is not the budget under bucket padding: a packet that fits
// maxUnit unpadded still goes to the next bucket, which may not.
func MaxPacket(t Transport, s Shaping, maxUnit int) int {
	return min(max(s.Padding.ceiling(maxUnit)-t.Overhead(s), 0), MaxPacketSize)
}

// MaxDelay is the most this end's shaping delays a packet; a control packet
// ([ControlWriter]) may wait up to MaxControlHold more.
func (s Shaping) MaxDelay() time.Duration { return s.BatchWindow + s.Jitter }

func (s Shaping) IsZero() bool { return s == Shaping{} }

func (s Shaping) Validate() error {
	_, err := s.message()
	return err
}

func (s Shaping) message() (*transportv1.Shaping, error) {
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidShaping, fmt.Sprintf(format, args...))
	}
	pb := &transportv1.Shaping{}
	p := s.Padding
	switch p.Mode {
	case PadNone:
		if p != (Padding{}) {
			return nil, invalid("padding sizes without a padding mode")
		}
	case PadToBuckets:
		if p.Min != 0 || p.Max != 0 {
			return nil, invalid("random bounds on bucket padding")
		}
		var sizes []uint32
		for i, b := range p.Buckets {
			if b == 0 {
				if i+1 < MaxBuckets && p.Buckets[i+1] != 0 {
					return nil, invalid("a zero bucket before %d", p.Buckets[i+1])
				}
				continue
			}
			sizes = append(sizes, uint32(b))
		}
		pb.Padding = &transportv1.Shaping_Buckets{Buckets: &transportv1.PadToBuckets{Sizes: sizes}}
	case PadRandom:
		if p.Buckets != ([MaxBuckets]uint16{}) {
			return nil, invalid("buckets on random padding")
		}
		pb.Padding = &transportv1.Shaping_Random{Random: &transportv1.PadRandom{Min: uint32(p.Min), Max: uint32(p.Max)}}
	default:
		return nil, invalid("padding mode %d", p.Mode)
	}
	us := func(name string, d, limit time.Duration) (uint32, error) {
		if d < 0 || d > limit || d%time.Microsecond != 0 {
			return 0, invalid("%s of %v (whole microseconds up to %v)", name, d, limit)
		}
		return uint32(d / time.Microsecond), nil
	}
	var err error
	if pb.BatchWindowUs, err = us("batch window", s.BatchWindow, MaxShapingDelay); err != nil {
		return nil, err
	}
	if pb.JitterUs, err = us("jitter", s.Jitter, MaxShapingDelay); err != nil {
		return nil, err
	}
	if pb.CoverIntervalUs, err = us("cover interval", s.CoverInterval, MaxCoverInterval); err != nil {
		return nil, err
	}
	if err := shaping.Check(pb); err != nil {
		return nil, err
	}
	return pb, nil
}

type ShapingSupport struct {
	Padding, Batching, Jitter, Cover bool
}

var AllShaping = ShapingSupport{Padding: true, Batching: true, Jitter: true, Cover: true}

func (sup ShapingSupport) Check(s Shaping) error {
	if err := s.Validate(); err != nil {
		return err
	}
	for _, c := range []struct {
		name      string
		asked, ok bool
	}{
		{"padding", s.Padding.Mode != PadNone, sup.Padding},
		{"batching", s.BatchWindow != 0, sup.Batching},
		{"timing jitter", s.Jitter != 0, sup.Jitter},
		{"cover traffic", s.CoverInterval != 0, sup.Cover},
	} {
		if c.asked && !c.ok {
			return fmt.Errorf("%w: %s", ErrUnsupportedShaping, c.name)
		}
	}
	return nil
}

// CheckBounds is Check for the adapter called name, which adds at most maxRandom
// bytes of random padding and sends units of at most maxUnit bytes.
func (sup ShapingSupport) CheckBounds(name string, s Shaping, maxRandom, maxUnit int) error {
	if err := sup.Check(s); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	p := s.Padding
	if int(p.Max) > maxRandom {
		return fmt.Errorf("%s: %w: random padding up to %d bytes, %s adds at most %d", name, ErrUnsupportedShaping, p.Max, name, maxRandom)
	}
	for _, b := range p.Buckets {
		if int(b) > maxUnit {
			return fmt.Errorf("%s: %w: a bucket of %d bytes, %s sends units of at most %d", name, ErrUnsupportedShaping, b, name, maxUnit)
		}
	}
	return nil
}

// ParseShaping rejects fields it doesn't know (ErrUnsupportedShaping), so a node
// too old for a setting refuses the link instead of ignoring the setting.
func ParseShaping(b []byte) (Shaping, error) {
	var s Shaping
	if len(b) == 0 {
		return s, nil
	}
	pb, err := shaping.Decode(b)
	if err != nil {
		return s, err
	}
	switch p := pb.GetPadding().(type) {
	case *transportv1.Shaping_Buckets:
		s.Padding.Mode = PadToBuckets
		for i, size := range p.Buckets.GetSizes() {
			s.Padding.Buckets[i] = uint16(size)
		}
	case *transportv1.Shaping_Random:
		s.Padding = Padding{Mode: PadRandom, Min: uint16(p.Random.GetMin()), Max: uint16(p.Random.GetMax())}
	}
	s.BatchWindow = time.Duration(pb.GetBatchWindowUs()) * time.Microsecond
	s.Jitter = time.Duration(pb.GetJitterUs()) * time.Microsecond
	s.CoverInterval = time.Duration(pb.GetCoverIntervalUs()) * time.Microsecond
	return s, nil
}

// Marshal encodes s as the map carries it. No shaping is empty.
func (s Shaping) Marshal() ([]byte, error) {
	pb, err := s.message()
	if err != nil || s.IsZero() {
		return nil, err
	}
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(pb)
	if err != nil {
		return nil, fmt.Errorf("transport: encode shaping: %w", err)
	}
	return b, nil
}

// SendStats is what shaping cost on the wire, for one link or a listener's links
// together.
type SendStats struct {
	Units        uint64 // datagrams or records
	Packets      uint64
	PacketBytes  uint64
	PaddingBytes uint64
	WireBytes    uint64 // whole units, before IP and UDP or TCP headers
}

// Overhead is the wire bytes per packet byte, less one.
func (s SendStats) Overhead() float64 {
	if s.PacketBytes == 0 {
		return 0
	}
	return float64(s.WireBytes)/float64(s.PacketBytes) - 1
}

type SendMeter struct {
	units, packets, packetBytes, paddingBytes, wireBytes atomic.Uint64
}

func (m *SendMeter) Sent(packets, packetBytes, paddingBytes, wireBytes int) {
	m.units.Add(1)
	m.packets.Add(uint64(packets))
	m.packetBytes.Add(uint64(packetBytes))
	m.paddingBytes.Add(uint64(paddingBytes))
	m.wireBytes.Add(uint64(wireBytes))
}

func (m *SendMeter) Stats() SendStats {
	return SendStats{
		Units:        m.units.Load(),
		Packets:      m.packets.Load(),
		PacketBytes:  m.packetBytes.Load(),
		PaddingBytes: m.paddingBytes.Load(),
		WireBytes:    m.wireBytes.Load(),
	}
}
