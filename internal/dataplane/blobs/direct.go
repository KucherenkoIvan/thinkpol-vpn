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

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
)

var (
	directMagic = [3]byte{'T', 'P', 'D'}

	errDirectRefused = errors.New("blobs: the peer opens no direct way")
)

const (
	directAddrSize = 4 + 2
	maxDirectAddrs = 8
)

func encodeDirectRequest(r direct.Request) [requestSize]byte {
	var b [requestSize]byte
	copy(b[:3], directMagic[:])
	b[3] = protocolVersion
	copy(b[4:36], r.Secret[:])
	return b
}

func decodeDirectRequest(b [requestSize]byte) (direct.Request, bool) {
	return direct.Request{Secret: [32]byte(b[4:36])}, [3]byte(b[:3]) == directMagic && b[3] == protocolVersion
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

// AskDirect is direct.Options' Ask: peer is one of the plan's, by an overlay
// address of its.
func (s *Service) AskDirect(ctx context.Context, peer netip.Addr, r direct.Request) (direct.Answer, error) {
	p := s.snapshot()
	local, ok := sourceFor(p.Local, peer)
	if !ok || !slices.ContainsFunc(p.Peers, func(x Peer) bool { return slices.Contains(x.Addrs, peer) }) {
		return direct.Answer{}, errNoSource
	}
	var a direct.Answer
	err := s.ask(ctx, p.Interface, local, netip.AddrPortFrom(peer, Port), encodeDirectRequest(r), 0,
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
			a.Addrs, err = readDirectAddrs(conn)
			return err
		})
	return a, err
}

func (s *Service) serveDirect(ctx context.Context, c net.Conn, key string, r direct.Request) {
	var err error
	if r.Addrs, err = readDirectAddrs(c); err != nil {
		return
	}
	peers := s.snapshot().Peers
	i := slices.IndexFunc(peers, func(p Peer) bool { return p.ID.String() == key })
	if s.answerDirect == nil || i < 0 {
		_, _ = c.Write([]byte{byte(statusNotHere)})
		return
	}
	a, err := s.answerDirect(ctx, peers[i].ID, r)
	if err != nil {
		s.log.Debug("no direct way for a peer", "peer", key, "err", err)
		_, _ = c.Write([]byte{byte(statusNotHere)})
		return
	}
	_ = writeDirectAddrs(c, []byte{byte(statusOK)}, a.Addrs)
}
