package blobs

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var (
	errProtocol = errors.New("blobs: the peer broke the protocol")
	errNotHere  = errors.New("blobs: the peer doesn't hold it")
	errBusy     = errors.New("blobs: the peer is busy")
	errNoSource = errors.New("blobs: no overlay address of the peer's family")
	errTooSlow  = errors.New("blobs: the transfer was too slow")
)

// resumes is per peer address, for a transfer that broke after making progress.
const resumes = 3

// fetchFrom returns unchecked data.
func (s *Service) fetchFrom(ctx context.Context, p Plan, peer Peer, ref netmap.BlobRef) ([]byte, error) {
	var buf []byte
	err := errNoSource
	for _, addr := range peer.Addrs {
		local, ok := sourceFor(p.Local, addr)
		if !ok {
			continue
		}
		for attempt := 0; ; attempt++ {
			before := len(buf)
			err = s.fetchOnce(ctx, p.Interface, local, netip.AddrPortFrom(addr, Port), ref, &buf)
			if err == nil {
				return buf, nil
			}
			if errors.Is(err, errNotHere) || errors.Is(err, errBusy) || errors.Is(err, errProtocol) || errors.Is(err, errTooSlow) || ctx.Err() != nil {
				return nil, err
			}
			if len(buf) == before || attempt == resumes {
				break
			}
		}
		if len(buf) > 0 {
			return nil, err // the peer had it; another address won't fare better
		}
	}
	return nil, err
}

func sourceFor(own []netip.Addr, addr netip.Addr) (netip.Addr, bool) {
	for _, a := range own {
		if a.Is4() == addr.Is4() {
			return a, true
		}
	}
	return netip.Addr{}, false
}

// fetchOnce appends what arrives to *buf, within DialTimeout plus what is left at
// MinRate: a peer that trickles can't hold the fetch loop up for longer.
func (s *Service) fetchOnce(ctx context.Context, iface string, local netip.Addr, remote netip.AddrPort, ref netmap.BlobRef, buf *[]byte) error {
	offset := uint64(len(*buf))
	req := request{sha256: ref.SHA256, offset: offset}.encode()
	return s.ask(ctx, iface, local, remote, req, ref.Size-offset, func(_ context.Context, conn net.Conn, idle func()) error {
		if err := readResponseHeader(conn, ref, offset); err != nil {
			return err
		}
		return readBlob(conn, ref.Size, buf, idle)
	})
}

// ask sends req on a connection of its own, which rest then uses, within
// DialTimeout plus what size takes at MinRate.
func (s *Service) ask(ctx context.Context, iface string, local netip.Addr, remote netip.AddrPort, req [requestSize]byte, size uint64,
	rest func(ctx context.Context, conn net.Conn, idle func()) error) (err error) {
	parent := ctx
	ctx, stopAll := context.WithTimeout(ctx, s.limits.transferTimeout(size, s.limits.MinRate))
	defer stopAll()
	defer func() {
		if err != nil && parent.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = errTooSlow
		}
	}()
	dctx, cancel := context.WithTimeout(ctx, s.limits.DialTimeout)
	conn, err := s.openConn(dctx, iface, local, remote)
	cancel()
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	idle := func() { _ = conn.SetDeadline(time.Now().Add(s.limits.IdleTimeout)) }
	idle()
	if _, err := conn.Write(req[:]); err != nil {
		return err
	}
	return rest(ctx, conn, idle)
}

func readResponseHeader(conn net.Conn, ref netmap.BlobRef, offset uint64) error {
	var st [1]byte
	if _, err := io.ReadFull(conn, st[:]); err != nil {
		return err
	}
	switch status(st[0]) {
	case statusOK:
	case statusNotHere, statusBadRequest: // the latter from a node at home, which hands on no lists
		return errNotHere
	case statusBusy:
		return errBusy
	default:
		return fmt.Errorf("%w: status %d", errProtocol, st[0])
	}
	var n [8]byte
	if _, err := io.ReadFull(conn, n[:]); err != nil {
		return err
	}
	if length := binary.BigEndian.Uint64(n[:]); length != ref.Size-offset {
		return fmt.Errorf("%w: %d bytes announced from offset %d of a %d-byte blob", errProtocol, length, offset, ref.Size)
	}
	return nil
}

func readBlob(conn net.Conn, size uint64, buf *[]byte, idle func()) error {
	if *buf == nil {
		*buf = make([]byte, 0, min(size, 64<<10))
	}
	chunk := make([]byte, 32<<10)
	for uint64(len(*buf)) < size {
		idle()
		want := min(uint64(len(chunk)), size-uint64(len(*buf)))
		k, err := conn.Read(chunk[:want])
		*buf = append(*buf, chunk[:k]...)
		if err != nil {
			if errors.Is(err, io.EOF) && uint64(len(*buf)) < size {
				return io.ErrUnexpectedEOF
			}
			if uint64(len(*buf)) < size {
				return err
			}
		}
	}
	return nil
}

func (s *Service) openConn(ctx context.Context, iface string, local netip.Addr, remote netip.AddrPort) (net.Conn, error) {
	if s.net.Dial != nil {
		return s.net.Dial(ctx, local, remote)
	}
	d := net.Dialer{LocalAddr: net.TCPAddrFromAddrPort(netip.AddrPortFrom(local, 0)), Control: bindTo(iface)}
	return d.DialContext(ctx, "tcp", remote.String()) //archcheck:ignore logic-reaches-host its one way out, which tests replace
}
