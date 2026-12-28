package transport

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"time"
)

// MaxPacketSize is the largest packet every link carries: room for the path
// layer's header around a WireGuard packet of any sane MTU, and under common
// UDP send limits.
const MaxPacketSize = 8192

var (
	ErrPacketSize = errors.New("transport: packet size out of range")
	// ErrPacketTooLong: the network under the link refused a packet as too long
	// for its path (EMSGSIZE), so the overlay's MTU is above what the link carries.
	ErrPacketTooLong = errors.New("transport: packet too long for the network path")
	// ErrRefused: the far end answered a dial, and as one that doesn't know the
	// credential. A transport whose far end doesn't answer such a dial never says it.
	ErrRefused = errors.New("transport: the far end doesn't know the credential")
	// ErrRevoked: the link's credential left the listener's peer table.
	ErrRevoked = errors.New("transport: credential revoked")
	// ErrSuperseded: a newer link with the same credential replaced this one.
	ErrSuperseded = errors.New("transport: superseded by a newer link")
)

// ClosedError is the error a closed link returns; cause may be nil.
func ClosedError(cause error) error {
	if cause == nil {
		return net.ErrClosed
	}
	return fmt.Errorf("%w: %w", net.ErrClosed, cause)
}

func CheckPacketSize(p []byte) error {
	if len(p) == 0 || len(p) > MaxPacketSize {
		return fmt.Errorf("%w: %d bytes", ErrPacketSize, len(p))
	}
	return nil
}

// SpaceID and NodeID have the sizes of netmap's, so converting is free without
// importing netmap here.
type (
	SpaceID [16]byte
	NodeID  [8]byte
)

func (id SpaceID) String() string { return hex.EncodeToString(id[:]) }
func (id NodeID) String() string  { return hex.EncodeToString(id[:]) }

type Identity struct {
	Space SpaceID
	Node  NodeID
	// Place: not the node itself, but a machine that asks to become it
	// (netmap.Place). Its links carry only that.
	Place bool
}

func (id Identity) String() string { return id.Space.String() + "/" + id.Node.String() }

// Link is one authenticated link between two adjacent nodes. The package
// documentation has the contract.
type Link interface {
	// ReadPacket copies one packet into p. A packet that doesn't fit is
	// dropped and io.ErrShortBuffer returned; MaxPacketSize bytes always fit.
	ReadPacket(p []byte) (int, error)
	// WritePacket may block for backpressure. It doesn't retain p.
	WritePacket(p []byte) error
	// Close also unblocks pending reads and writes.
	Close() error
	LocalAddr() net.Addr
	// RemoteAddr is as last seen: datagram transports may follow a peer whose
	// address changes.
	RemoteAddr() net.Addr
	// Health is the transport's own verdict on the link. It must not block.
	Health() Report
	// Diag is for the status only, by snake_case key; the path layer never reads
	// it. It must not block, and may be nil.
	Diag() map[string]string
}

// ControlWriter is a Link that treats apart the packets that keep it warm or
// measure it (the path layer's probes and replies, keepalives). Their own rhythm
// is a fingerprint, so the transport may pad and jitter them like data, hold one
// for up to MaxControlHold to ride with the next unit, or send it as a cover
// unit. The far end reads them as ordinary packets.
//
// WireGuard's packets, keepalives too, always go by WritePacket. A round trip
// timed with control packets is an upper bound, off by up to 2 × MaxControlHold
// plus both ends' Shaping.MaxDelay: liveness can rest on it, latency comparisons
// must not, unless they allow for that.
type ControlWriter interface {
	WriteControl(p []byte) error
}

// MaxControlHold is the longest a ControlWriter holds a control packet. Probe
// timeouts must allow for it twice (probe and reply).
const MaxControlHold = 500 * time.Millisecond

func WriteControl(l Link, p []byte) error {
	if cw, ok := l.(ControlWriter); ok {
		return cw.WriteControl(p)
	}
	return l.WritePacket(p)
}

// Suspender is a Link that has a say in whether it is suspended: closed because nobody has
// anything to say, until the next packet dials anew (package path, "Suspended links").
type Suspender interface {
	// MaySuspend is asked of a quiet link that was dialed, every 2 s for as long as it says
	// no: the link then stays as it is. It must not block.
	MaySuspend() bool
	// Suspend comes in place of Close, at both ends, and closes the link as that does, but
	// may leave a blocked read or write a moment longer. What was written before still goes
	// out. It must not block.
	Suspend()
}

type DialConfig struct {
	Credential []byte
	// Settings is the transport's own message, encoded by the admin app.
	Settings []byte
	// Shaping is of what this end sends.
	Shaping Shaping
}

// Dialer opens links; one serves every link of its transport.
type Dialer interface {
	// endpoint is an IP literal and port, or empty where CheckEndpoint takes that.
	Dial(ctx context.Context, endpoint string, cfg DialConfig) (Link, error)
}

type Listener interface {
	// Accept's identity is from the peer table. The link may already be closed,
	// e.g. revoked between its first packet and Accept.
	Accept(ctx context.Context) (Link, Identity, error)
	Addr() net.Addr
	// Close also closes every link the listener accepted.
	Close() error
}

// Camouflage gets whatever fails a listener's authentication, instead of an
// answer. It must not block the listener for long.
type Camouflage interface {
	// Datagram's p is valid only during the call.
	Datagram(p []byte, from net.Addr)
	// Stream owns conn from then on; consumed is what the transport already
	// read from it.
	Stream(conn net.Conn, consumed []byte)
}

// Drop is the camouflage of silence: datagrams vanish, streams are closed.
type Drop struct{}

func (Drop) Datagram([]byte, net.Addr) {}

func (Drop) Stream(conn net.Conn, _ []byte) { _ = conn.Close() }

func OrDrop(c Camouflage) Camouflage {
	if c == nil {
		return Drop{}
	}
	return c
}
