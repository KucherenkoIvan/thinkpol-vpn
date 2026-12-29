package program

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

// suspendWithin is how long a program has to hear that its link is suspended.
const suspendWithin = time.Second

type link struct {
	stream        grpc.BidiStreamingClient[pluginv1.LinkRequest, pluginv1.LinkResponse]
	cancel        context.CancelFunc
	local, remote addr

	closeOnce sync.Once
	closed    chan struct{}
	closeErr  error
	onClose   func()

	readMu sync.Mutex
	unread [][]byte
	stays  atomic.Bool // by the program's last word it can't be suspended

	writeMu sync.Mutex
	held    [][]byte // the buffers behind its end are reused
}

// open starts the call of one link and waits until the program says that it is open.
func (t *Transport) open(ctx context.Context, client pluginv1.TransportServiceClient, remote string, first *pluginv1.LinkRequest) (*link, error) {
	l, err := t.start(ctx, client, remote, first)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, l.cancel)
	m, err := l.stream.Recv()
	if !stop() && ctx.Err() != nil {
		err = ctx.Err()
	}
	switch {
	case errors.Is(err, io.EOF):
		err = errors.New("the program ended the link before it was open")
	case status.Code(err) == codes.Unauthenticated && ctx.Err() == nil:
		err = fmt.Errorf("%w: %w", transport.ErrRefused, said(err))
	case err != nil && ctx.Err() == nil:
		err = said(err)
	}
	if err != nil {
		l.cancel()
		return nil, err
	}
	l.take(m)
	return l, nil
}

func (l *link) take(m *pluginv1.LinkResponse) {
	l.unread = m.GetPackets()
	if m.MaySuspend != nil {
		l.stays.Store(!m.GetMaySuspend())
	}
}

// start gives up when ctx ends: a program that takes no calls holds one up without end.
func (t *Transport) start(ctx context.Context, client pluginv1.TransportServiceClient, remote string, first *pluginv1.LinkRequest) (*link, error) {
	sctx, cancel := context.WithCancel(context.Background())
	defer context.AfterFunc(ctx, cancel)()
	stream, err := client.Link(sctx)
	if err == nil {
		err = stream.Send(first)
	}
	if err != nil && !errors.Is(err, io.EOF) { // which the first read explains
		cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, said(err)
	}
	return &link{stream: stream, cancel: cancel, local: addr{t.name, ""}, remote: addr{t.name, remote}, closed: make(chan struct{})}, nil
}

func (l *link) shut(cause error) { l.end(cause, l.cancel) }

func (l *link) end(cause error, endCall func()) {
	l.closeOnce.Do(func() {
		l.closeErr = transport.ClosedError(cause)
		close(l.closed)
		endCall()
		if l.onClose != nil {
			l.onClose()
		}
	})
}

func (l *link) err() error {
	select {
	case <-l.closed:
		return l.closeErr
	default:
		return nil
	}
}

func (l *link) Close() error {
	l.shut(nil)
	return nil
}

func (l *link) MaySuspend() bool { return !l.stays.Load() }

// Suspend tells the program, which may not read, and ends the call later: a program that
// doesn't hear in time that the link is suspended takes the far end's hanging up for a
// failure.
func (l *link) Suspend() {
	l.end(nil, func() {
		time.AfterFunc(suspendWithin, l.cancel)
		go func() {
			l.writeMu.Lock()
			defer l.writeMu.Unlock()
			_ = l.stream.Send(&pluginv1.LinkRequest{Suspended: true})
		}()
	})
}

func (l *link) ReadPacket(p []byte) (int, error) {
	l.readMu.Lock()
	defer l.readMu.Unlock()
	for {
		if err := l.err(); err != nil {
			return 0, err
		}
		for len(l.unread) > 0 {
			next := l.unread[0]
			l.unread = l.unread[1:]
			switch {
			case transport.CheckPacketSize(next) != nil: // no link's packet: dropped
			case len(next) > len(p):
				return 0, io.ErrShortBuffer
			default:
				return copy(p, next), nil
			}
		}
		m, err := l.stream.Recv()
		if err != nil {
			l.shut(said(err))
			continue
		}
		l.take(m)
	}
}

func (l *link) WritePacket(p []byte) error {
	if err := transport.CheckPacketSize(p); err != nil {
		return err
	}
	_, _, err := l.WriteFrame(p, false)
	return err
}

func (l *link) Batching() bool { return true }

// WriteFrame's unit is one message.
func (l *link) WriteFrame(f []byte, more bool) (held int, capped bool, err error) {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	if err := l.err(); err != nil {
		return 0, false, err
	}
	var refused error
	if len(f) > 0 {
		if refused = transport.CheckPacketSize(f); refused == nil {
			l.hold(f)
		}
	}
	capped = len(l.held) == maxPackets
	if more && !capped {
		return len(l.held), false, refused
	}
	if len(l.held) > 0 {
		err = l.stream.Send(&pluginv1.LinkRequest{Packets: l.held})
		l.held = l.held[:0]
	}
	if err != nil {
		if closed := l.err(); closed != nil {
			return 0, false, closed
		}
		// The read that is pending gets the program's reason.
		return 0, false, transport.ClosedError(nil)
	}
	return 0, capped, refused
}

func (l *link) hold(f []byte) {
	n := len(l.held)
	if n == cap(l.held) {
		l.held = append(l.held, nil)
	}
	l.held = l.held[:n+1]
	l.held[n] = append(l.held[n][:0], f...)
}

func (l *link) LocalAddr() net.Addr      { return l.local }
func (l *link) RemoteAddr() net.Addr     { return l.remote }
func (l *link) Health() transport.Report { return transport.Report{} }
func (l *link) Diag() map[string]string  { return nil }
