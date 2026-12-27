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
	p2pMagic = [3]byte{'T', 'P', 'D'}

	errP2PRefused = errors.New("blobs: the peer opens no p2p link")
)

const (
	p2pAddrSize = 4 + 2
	maxP2PAddrs = 8
)

// P2PRequest asks a peer for a p2p link: what the two ends prove themselves by
// and where the asking one may be reached.
type P2PRequest struct {
	Secret [32]byte
	Addrs  []netip.AddrPort
}

func encodeP2PRequest(r P2PRequest) [requestSize]byte {
	var b [requestSize]byte
	copy(b[:3], p2pMagic[:])
	b[3] = protocolVersion
	copy(b[4:36], r.Secret[:])
	return b
}

// writeP2PAddrs leaves out what isn't IPv4, and those past maxP2PAddrs.
func writeP2PAddrs(w io.Writer, before []byte, addrs []netip.AddrPort) error {
	addrs = slices.DeleteFunc(slices.Clone(addrs), func(a netip.AddrPort) bool { return !a.Addr().Is4() })
	addrs = addrs[:min(len(addrs), maxP2PAddrs)]
	b := append(before, byte(len(addrs)))
	for _, a := range addrs {
		b = append(b, a.Addr().AsSlice()...)
		b = binary.BigEndian.AppendUint16(b, a.Port())
	}
	_, err := w.Write(b)
	return err
}

func readP2PAddrs(r io.Reader) ([]netip.AddrPort, error) {
	var n [1]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return nil, err
	}
	if n[0] > maxP2PAddrs {
		return nil, fmt.Errorf("%w: %d addresses", errProtocol, n[0])
	}
	b := make([]byte, int(n[0])*p2pAddrSize)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	var addrs []netip.AddrPort
	for ; len(b) > 0; b = b[p2pAddrSize:] {
		addrs = append(addrs, netip.AddrPortFrom(netip.AddrFrom4([4]byte(b)), binary.BigEndian.Uint16(b[4:])))
	}
	return addrs, nil
}

// AskP2P returns where peer, one of the plan's by an overlay address of its, may
// be reached.
func (s *Service) AskP2P(ctx context.Context, peer netip.Addr, r P2PRequest) (addrs []netip.AddrPort, err error) {
	p := s.snapshot()
	local, ok := sourceFor(p.Local, peer)
	if !ok || !slices.ContainsFunc(p.Peers, func(x Peer) bool { return slices.Contains(x.Addrs, peer) }) {
		return nil, errNoSource
	}
	err = s.ask(ctx, p.Interface, local, netip.AddrPortFrom(peer, Port), encodeP2PRequest(r), 0,
		func(_ context.Context, conn net.Conn, _ func()) error {
			if err := writeP2PAddrs(conn, nil, r.Addrs); err != nil {
				return err
			}
			st, err := readStatus(conn)
			switch {
			case err != nil:
				return err
			case st == statusBusy:
				return errBusy
			case st != statusOK:
				return errP2PRefused
			}
			addrs, err = readP2PAddrs(conn)
			return err
		})
	return addrs, err
}

func (s *Service) serveP2P(ctx context.Context, q *question, answer func(context.Context, netmap.NodeID, P2PRequest) ([]netip.AddrPort, error)) {
	r := P2PRequest{Secret: [32]byte(q.head[4:36])}
	var err error
	if r.Addrs, err = readP2PAddrs(q.conn); err != nil {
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
		s.log.Debug("no p2p link for a peer", "peer", q.peer, "err", err)
		_, _ = q.conn.Write([]byte{byte(statusNotHere)})
		return
	}
	_ = writeP2PAddrs(q.conn, []byte{byte(statusOK)}, addrs)
}
