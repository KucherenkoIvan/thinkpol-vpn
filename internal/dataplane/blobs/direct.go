package blobs

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var (
	directMagic = [3]byte{'T', 'P', 'D'}

	errDirectRefused = errors.New("blobs: the peer opens no direct way")
)

const (
	directAddrSize = 4 + 2
	maxDirectAddrs = 8
)

// DirectRequest asks a peer for a direct way: what the two ends prove themselves by
// and where the asking one may be reached.
type DirectRequest struct {
	Secret [32]byte
	Addrs  []netip.AddrPort
}

func encodeDirectRequest(r DirectRequest) [requestSize]byte {
	var b [requestSize]byte
	copy(b[:3], directMagic[:])
	b[3] = protocolVersion
	copy(b[4:36], r.Secret[:])
	return b
}

// writeDirectAddrs leaves out what isn't IPv4, and those past maxDirectAddrs.
func writeDirectAddrs(w io.Writer, before []byte, addrs []netip.AddrPort) error {
	addrs = slices.DeleteFunc(slices.Clone(addrs), func(a netip.AddrPort) bool { return !a.Addr().Is4() })
	addrs = addrs[:min(len(addrs), maxDirectAddrs)]
	b := append(before, byte(len(addrs)))
	for _, a := range addrs {
		b = append(b, a.Addr().AsSlice()...)
		b = binary.BigEndian.AppendUint16(b, a.Port())
	}
	_, err := w.Write(b)
	return err
}

func readDirectAddrs(r io.Reader) ([]netip.AddrPort, error) {
	var n [1]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return nil, err
	}
	if n[0] > maxDirectAddrs {
		return nil, fmt.Errorf("%w: %d addresses", errProtocol, n[0])
	}
	b := make([]byte, int(n[0])*directAddrSize)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	var addrs []netip.AddrPort
	for ; len(b) > 0; b = b[directAddrSize:] {
		addrs = append(addrs, netip.AddrPortFrom(netip.AddrFrom4([4]byte(b)), binary.BigEndian.Uint16(b[4:])))
	}
	return addrs, nil
}

// AskDirect returns where peer, one of the plan's by an overlay address of its, may
// be reached.
func (s *Service) AskDirect(ctx context.Context, peer netip.Addr, r DirectRequest) (addrs []netip.AddrPort, err error) {
	p := s.snapshot()
	local, ok := sourceFor(p.Local, peer)
	if !ok || !slices.ContainsFunc(p.Peers, func(x Peer) bool { return slices.Contains(x.Addrs, peer) }) {
		return nil, errNoSource
	}
	err = s.ask(ctx, p.Interface, local, netip.AddrPortFrom(peer, Port), encodeDirectRequest(r), 0,
		func(_ context.Context, conn net.Conn, _ func()) error {
			if err := writeDirectAddrs(conn, nil, r.Addrs); err != nil {
				return err
			}
			st, err := readStatus(conn)
			switch {
			case err != nil:
				return err
			case st == statusBusy:
				return errBusy
			case st != statusOK:
				return errDirectRefused
			}
			addrs, err = readDirectAddrs(conn)
			return err
		})
	return addrs, err
}

func (s *Service) serveDirect(ctx context.Context, q *question, answer func(context.Context, netmap.NodeID, DirectRequest) ([]netip.AddrPort, error)) {
	r := DirectRequest{Secret: [32]byte(q.head[4:36])}
	var err error
	if r.Addrs, err = readDirectAddrs(q.conn); err != nil {
		return
	}
	peers := s.snapshot().Peers
	i := slices.IndexFunc(peers, func(p Peer) bool { return p.ID.String() == q.peer })
	if i < 0 {
		_, _ = q.conn.Write([]byte{byte(statusNotHere)})
		return
	}
	addrs, err := answer(ctx, peers[i].ID, r)
	if err != nil {
		s.log.Debug("no direct way for a peer", "peer", q.peer, "err", err)
		_, _ = q.conn.Write([]byte{byte(statusNotHere)})
		return
	}
	_ = writeDirectAddrs(q.conn, []byte{byte(statusOK)}, addrs)
}
