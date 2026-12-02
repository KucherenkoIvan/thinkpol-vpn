package reality

import (
	"bufio"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// closeNotifyWait bounds how long Close waits to send TLS's close_notify
// to a peer that isn't reading.
const closeNotifyWait = time.Second

// link is one end of a reality link: frames over an established TLS
// connection (uTLS's on the dialing end, REALITY's on the listening end).
type link struct {
	tls  net.Conn
	tcp  net.Conn
	peer transport.Identity // on the listening end

	shaping atomic.Pointer[transport.Shaping]
	meter   *transport.SendMeter

	// unsent is the TCP_NOTSENT_LOWAT set on tcp; auto re-sets it from
	// the path layer's view (ObservePath).
	unsent atomic.Int64
	auto   bool

	rmu sync.Mutex
	r   *bufio.Reader

	wmu  sync.Mutex
	wbuf []byte

	once    sync.Once
	done    chan struct{}
	cause   error // set before done closes
	onClose func(*link)
}

var (
	_ transport.Link         = (*link)(nil)
	_ transport.ResendReader = (*link)(nil)
	_ transport.PathObserver = (*link)(nil)
)

func newLink(tlsConn, tcp net.Conn, s transport.Shaping, meter *transport.SendMeter, onClose func(*link)) *link {
	l := &link{
		tls:     tlsConn,
		tcp:     tcp,
		meter:   meter,
		r:       bufio.NewReaderSize(tlsConn, maxPlaintext),
		done:    make(chan struct{}),
		onClose: onClose,
	}
	l.setShaping(s)
	return l
}

func (l *link) setShaping(s transport.Shaping) {
	s = effectiveShaping(s)
	l.shaping.Store(&s)
}

// effectiveShaping is the shaping a link with shaping s writes with: s,
// but padded to MinRecord where it asks for no padding. A link never
// writes unpadded records, so PadNone can't be asked for on reality.
func effectiveShaping(s transport.Shaping) transport.Shaping {
	if s.Padding.Mode == transport.PadNone {
		s.Padding = defaultPadding
	}
	return s
}

// MinRecord is the smallest record a link writes when its shaping asks for
// no padding: every record is padded to at least this size, header and
// tag included, so WireGuard's handshake messages never show in records
// of their own sizes, and a rekey's exchange falls out of the sizes the
// lab's wireguard-rhythm censor watches (up to a handshake message plus
// 256 bytes). Bigger records go as they are.
const MinRecord = 512

var defaultPadding = func() transport.Padding {
	p := transport.Padding{Mode: transport.PadToBuckets}
	p.Buckets[0] = MinRecord
	return p
}()

func (l *link) ReadPacket(p []byte) (int, error) {
	l.rmu.Lock()
	defer l.rmu.Unlock()
	if l.isClosed() {
		return 0, l.closedErr()
	}
	n, err := readPacket(l.r, p)
	switch {
	case err == nil, errors.Is(err, io.ErrShortBuffer):
		return n, err
	case l.isClosed():
		return 0, l.closedErr()
	}
	l.close(err)
	return 0, l.closedErr()
}

func (l *link) WritePacket(p []byte) error {
	if err := transport.CheckPacketSize(p); err != nil {
		return err
	}
	l.wmu.Lock()
	defer l.wmu.Unlock()
	if l.isClosed() {
		return l.closedErr()
	}
	l.wbuf = appendUnit(l.wbuf[:0], p, l.shaping.Load().Padding)
	if _, err := l.tls.Write(l.wbuf); err != nil {
		if !l.isClosed() {
			l.close(err)
		}
		return l.closedErr()
	}
	if l.meter != nil {
		pad := len(l.wbuf) - frameHeader - len(p)
		l.meter.Sent(1, len(p), pad, len(l.wbuf)+recordOverhead)
	}
	return nil
}

// ObservePath re-sets an auto-bounded link's unsent bound from v
// (transport.NotSentFor) once it moved by a step. A bound the socket
// refuses is tried again at the next view.
func (l *link) ObservePath(v transport.PathView) {
	if !l.auto || l.isClosed() {
		return
	}
	cur := int(l.unsent.Load())
	next := transport.NotSentFor(cur, v)
	if next != cur && transport.SetTCPNotSentLowat(l.tcp, next) == nil {
		l.unsent.Store(int64(next))
	}
}

// Resends reads the TCP connection's send counters (transport.TCPResends).
func (l *link) Resends() (transport.Resends, bool) {
	if l.isClosed() {
		return transport.Resends{}, false
	}
	return transport.TCPResends(l.tcp)
}

func (l *link) Close() error {
	l.close(nil)
	return nil
}

// close closes the link once, with cause: nil when closed on purpose.
func (l *link) close(cause error) {
	l.once.Do(func() {
		l.cause = cause
		close(l.done)
		_ = l.tcp.SetWriteDeadline(time.Now().Add(closeNotifyWait))
		_ = l.tls.Close()
		_ = l.tcp.Close()
		if l.onClose != nil {
			l.onClose(l)
		}
	})
}

func (l *link) isClosed() bool {
	select {
	case <-l.done:
		return true
	default:
		return false
	}
}

func (l *link) closedErr() error {
	<-l.done
	return transport.ClosedError(l.cause)
}

func (l *link) LocalAddr() net.Addr  { return l.tcp.LocalAddr() }
func (l *link) RemoteAddr() net.Addr { return l.tcp.RemoteAddr() }
