package udp

import (
	"crypto/cipher"
	"net"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// maxBatch is how many datagrams a link writes together at most. The kernel splits
// no more than 64 from one message.
const maxBatch = 64

// writer is the writing half of both ends' links: one datagram per packet, those of
// the packets queued together written together.
type writer struct {
	t      *Transport
	pc     transport.BatchConn
	meter  *transport.SendMeter
	sender senderID
	seals  func() (cipher.AEAD, *rotatingID, transport.Padding)
	to     func() net.Addr
	closed func() error // nil while the link is open

	mu      sync.Mutex
	counter uint64
	held    [][]byte // sealed, not written; the buffers behind its end are reused
}

func (w *writer) Batching() bool { return true }

func (w *writer) WritePacket(p []byte) error {
	if err := transport.CheckPacketSize(p); err != nil {
		return err
	}
	_, _, err := w.WriteFrame(p, false)
	return err
}

func (w *writer) WriteFrame(f []byte, more bool) (held int, capped bool, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.closed(); err != nil {
		return 0, false, err
	}
	var refused error
	if len(f) > 0 {
		if refused = transport.CheckPacketSize(f); refused == nil {
			w.sealLocked(f)
		}
	}
	capped = len(w.held) == maxBatch
	if more && !capped {
		return len(w.held), false, refused
	}
	if len(w.held) > 0 {
		err = w.pc.WriteBatch(w.held, w.to())
		w.held = w.held[:0]
	}
	switch {
	case refused != nil:
		return 0, capped, refused
	case err == nil:
		return 0, capped, nil
	}
	if closed := w.closed(); closed != nil {
		return 0, false, closed
	}
	return 0, capped, writeError(err)
}

func (w *writer) sealLocked(p []byte) {
	n := len(w.held)
	if n == cap(w.held) {
		w.held = append(w.held, nil)
	}
	w.held = w.held[:n+1]
	aead, out, padding := w.seals()
	now := w.t.now()
	d := seal(w.held[n][:0], aead, out.at(epochOf(now)), w.sender, now, w.counter, p, padding)
	w.counter++
	w.held[n] = d
	w.meter.Sent(1, len(p), len(d)-Overhead-len(p), len(d))
}
