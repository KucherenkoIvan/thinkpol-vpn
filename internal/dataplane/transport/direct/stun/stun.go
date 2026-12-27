// Package stun is direct's observer at a public STUN server (RFC 8489): a binding
// request without attributes. The answer proves only that who sent it saw the request.
package stun

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
)

type question struct {
	at      netip.AddrPort
	request [headerSize]byte
}

const (
	headerSize       = 20
	typeRequest      = 0x0001
	typeAnswer       = 0x0101
	magic            = 0x2112a442
	xorMappedAddress = 0x0020
)

// New is for one attempt.
func New(at netip.AddrPort) direct.Observer {
	o := question{at: at}
	binary.BigEndian.PutUint16(o.request[:], typeRequest)
	binary.BigEndian.PutUint32(o.request[4:], magic)
	_, _ = rand.Read(o.request[8:]) // the transaction's id
	return o
}

func (o question) At() netip.AddrPort { return o.at }
func (o question) Question() []byte   { return o.request[:] }

func (o question) Answer(d []byte) (seen netip.AddrPort, ok bool) {
	if len(d) < headerSize || binary.BigEndian.Uint16(d) != typeAnswer || !bytes.Equal(d[4:headerSize], o.request[4:]) {
		return seen, false
	}
	for d = d[headerSize:]; len(d) >= 4; {
		kind, size := binary.BigEndian.Uint16(d), int(binary.BigEndian.Uint16(d[2:]))
		if d = d[4:]; size > len(d) {
			break
		}
		if kind == xorMappedAddress && size == 8 && d[1] == 1 { // IPv4
			port := binary.BigEndian.Uint16(d[2:]) ^ magic>>16
			ip := binary.BigEndian.Uint32(d[4:]) ^ magic
			return netip.AddrPortFrom(netip.AddrFrom4([4]byte(binary.BigEndian.AppendUint32(nil, ip))), port), true
		}
		d = d[min(len(d), (size+3)&^3):] // padded to four bytes
	}
	return seen, false
}
