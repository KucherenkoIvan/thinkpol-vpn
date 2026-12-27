package udp

import (
	"context"
	"crypto/cipher"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Dial only opens a socket of the link's own: there is no handshake, and the
// listener learns of the link from its first packet. A redial with the same
// credential carries on the listener's existing link.
func (t *Transport) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("udp: dial %s: %w", endpoint, err)
	}
	if err := t.CheckEndpoint(endpoint, cfg); err != nil {
		return nil, err
	}
	nd := net.Dialer{Control: t.control}
	conn, err := nd.DialContext(ctx, "udp", endpoint)
	if err != nil {
		return nil, fmt.Errorf("udp: dial: %w", err)
	}
	return t.dialOn(conn, transport.NewBatchConn(conn.(*net.UDPConn)), cfg), nil
}

// DialOn makes a link to the listener at to of a socket that isn't connected. The
// link owns pc from then on, and is its only reader.
func (t *Transport) DialOn(pc transport.BatchConn, to net.Addr, cfg transport.DialConfig) transport.Link {
	c := connected{pc, to}
	return t.dialOn(c, c, cfg)
}

type connected struct {
	transport.BatchConn
	to net.Addr
}

func (c connected) WriteBatch(ds [][]byte, _ net.Addr) error { return c.BatchConn.WriteBatch(ds, c.to) }

func (c connected) RemoteAddr() net.Addr { return c.to }

// remoteConn is what a dialed link needs of its socket besides reading and writing.
type remoteConn interface {
	LocalAddr() net.Addr
	RemoteAddr() net.Addr
	Close() error
}

// dialOn owns conn, which pc reads and writes.
func (t *Transport) dialOn(conn remoteConn, pc transport.BatchConn, cfg transport.DialConfig) *dialLink {
	secret := cfg.Credential
	dl := &dialLink{
		conn:   conn,
		secret: secret,
		recv:   newAEAD(secret, toDialer),
	}
	send, out := newAEAD(secret, toListener), &rotatingID{secret: secret, dir: toListener}
	dl.writer = writer{
		t: t, pc: pc, meter: new(transport.SendMeter), sender: newSenderID(t.now()),
		seals:  func() (cipher.AEAD, *rotatingID, transport.Padding) { return send, out, cfg.Shaping.Padding },
		to:     func() net.Addr { return nil },
		closed: dl.closedErr,
	}
	return dl
}

type dialLink struct {
	conn   remoteConn // read and written through the writer's pc
	secret []byte
	recv   cipher.AEAD
	writer

	isClosed atomic.Bool
	admitLadder

	readMu  sync.Mutex
	batch   []transport.Datagram // read, not yet opened
	pending []byte               // frames of the last datagram opened, not yet read, in batch's memory
	senders senders              // a restarted listener is a new sender
	in      idWindow
}

func (dl *dialLink) Sent() transport.SendStats { return dl.meter.Stats() }

func (dl *dialLink) Counters() Counters { return dl.counters.snapshot() }

// Health: udp has no loss view, so no rule yet.
func (dl *dialLink) Health() transport.Report { return transport.Report{} }

func (dl *dialLink) Diag() map[string]string { return nil }

func (dl *dialLink) ReadPacket(p []byte) (int, error) {
	dl.readMu.Lock()
	defer dl.readMu.Unlock()
	var b backoff
	for {
		var packet []byte
		if packet, dl.pending = nextFrame(dl.pending); packet != nil {
			if len(packet) > len(p) {
				return 0, io.ErrShortBuffer
			}
			return copy(p, packet), nil
		}
		if len(dl.batch) > 0 && !dl.isClosed.Load() {
			d := dl.batch[0].B
			dl.batch = dl.batch[1:]
			dl.pending = dl.receive(d)
			continue
		}
		var err error
		if dl.batch, err = dl.pc.ReadBatch(); err != nil {
			if dl.isClosed.Load() || errors.Is(err, net.ErrClosed) {
				return 0, transport.ClosedError(nil)
			}
			var netErr net.Error
			if errors.As(err, &netErr) {
				b.wait() // e.g. ECONNREFUSED from an ICMP error: the listener may come back
				continue
			}
			_ = dl.Close()
			return 0, transport.ClosedError(fmt.Errorf("udp: read: %w", err))
		}
		b.reset()
	}
}

func (dl *dialLink) receive(d []byte) []byte {
	now := dl.t.now()
	id, ok := idOf(d)
	if !ok || !dl.in.recognises(dl.secret, toDialer, epochOf(now), id) {
		dl.counters.unauthenticated.Add(1)
		return nil
	}
	// Opened in place: nothing else needs the datagram.
	o, v := dl.admitOne(d[clearSize:clearSize], &dl.senders, dl.recv, d, now)
	if v < deliver {
		return nil
	}
	dl.counters.received(o.packets)
	return o.frames
}

func (dl *dialLink) closedErr() error {
	if dl.isClosed.Load() {
		return transport.ClosedError(nil)
	}
	return nil
}

func (dl *dialLink) Close() error {
	if dl.isClosed.Swap(true) {
		return nil
	}
	return dl.conn.Close()
}

func (dl *dialLink) LocalAddr() net.Addr  { return dl.conn.LocalAddr() }
func (dl *dialLink) RemoteAddr() net.Addr { return dl.conn.RemoteAddr() }
