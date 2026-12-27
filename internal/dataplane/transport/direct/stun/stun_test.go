package stun

import (
	"encoding/binary"
	"encoding/hex"
	"net/netip"
	"testing"
)

var server = netip.MustParseAddrPort("192.0.2.8:3478")

func reply(request []byte, seen netip.AddrPort) []byte {
	b := binary.BigEndian.AppendUint16(nil, typeAnswer)
	b = binary.BigEndian.AppendUint16(b, 16+12)
	b = append(b, request[4:headerSize]...)
	b = append(b, 0x80, 0x22, 0, 5, 't', 'e', 's', 't', 's', 0, 0, 0) // SOFTWARE, padded
	b = append(b, 0, xorMappedAddress, 0, 8, 0, 1)
	b = binary.BigEndian.AppendUint16(b, seen.Port()^0x2112)
	ip := seen.Addr().As4()
	return binary.BigEndian.AppendUint32(b, binary.BigEndian.Uint32(ip[:])^magic)
}

func TestAnswer(t *testing.T) {
	o := New(server)
	seen := netip.MustParseAddrPort("198.51.100.1:40000")
	if got, ok := o.Answer(reply(o.Question(), seen)); !ok || got != seen {
		t.Errorf("got %v, %v", got, ok)
	}
	if _, ok := o.Answer(reply(New(server).Question(), seen)); ok {
		t.Error("another request's answer taken")
	}
	if _, ok := o.Answer(o.Question()); ok {
		t.Error("the request taken for its answer")
	}
	// RFC 5769, 2.2: a response as a server of today sends it.
	r := question{}
	copy(r.request[4:], unhex(t, "2112a442b7e7a701bc34d686fa87dfae"))
	d := unhex(t, "0101003c2112a442b7e7a701bc34d686fa87dfae8022000b7465737420766563746f7220"+
		"002000080001a147e112a643000800142b91f599fd9e90c38c7489f92af9ba53f06be7d780280004c07d4c96")
	if got, ok := r.Answer(d); !ok || got != netip.MustParseAddrPort("192.0.2.1:32853") {
		t.Errorf("the RFC's answer: got %v, %v", got, ok)
	}
}

func unhex(t *testing.T, s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func FuzzAnswer(f *testing.F) {
	o := New(server).(question)
	f.Add(reply(o.Question(), netip.MustParseAddrPort("198.51.100.1:40000"))[headerSize:])
	f.Fuzz(func(_ *testing.T, attributes []byte) {
		o.Answer(append(append([]byte{1, 1, 0, 0}, o.request[4:]...), attributes...))
	})
}
