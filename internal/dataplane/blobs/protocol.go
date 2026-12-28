package blobs

import "encoding/binary"

// Port is served on overlay addresses only.
const Port uint16 = 4717

const (
	protocolVersion = 1
	requestSize     = 4 + 32 + 8
	// A statusOK response's status and length.
	responseHeaderSize = 1 + 8
)

var requestMagic = [3]byte{'T', 'P', 'B'}

// status is a response's first byte.
type status byte

const (
	statusOK status = iota
	// statusNotHere: the server holds no such blob (or won't say).
	statusNotHere
	statusBusy
	// statusBadRequest: malformed, of a kind the node doesn't answer, or the
	// offset is past the blob's end.
	statusBadRequest
	// The answers to a mapRequest, besides statusOK with the server's map.
	// statusSame: neither end's map is news to the other, or the server took it.
	statusSame
	// statusSend: the server wants the asker's map.
	statusSend
)

type request struct {
	sha256 [32]byte
	offset uint64
}

func (r request) encode() [requestSize]byte {
	var b [requestSize]byte
	copy(b[:3], requestMagic[:])
	b[3] = protocolVersion
	copy(b[4:36], r.sha256[:])
	binary.BigEndian.PutUint64(b[36:], r.offset)
	return b
}

func decodeRequest(b [requestSize]byte) request {
	return request{sha256: [32]byte(b[4:36]), offset: binary.BigEndian.Uint64(b[36:])}
}

var mapMagic = [3]byte{'T', 'P', 'M'}

// mapRequest is a request's size, so a server reads one size.
type mapRequest struct {
	// have is the newest version the asker took, which it may not run (yet).
	have uint64
	// The map it runs and offers.
	version, size uint64
}

func (r mapRequest) encode() [requestSize]byte {
	var b [requestSize]byte
	copy(b[:3], mapMagic[:])
	b[3] = protocolVersion
	binary.BigEndian.PutUint64(b[4:], r.have)
	binary.BigEndian.PutUint64(b[12:], r.version)
	binary.BigEndian.PutUint64(b[20:], r.size)
	return b
}

var watchMagic = [3]byte{'T', 'P', 'W'}

// watchRequest is a request's size too.
type watchRequest struct {
	// have is what the asker has already: zero for nothing.
	have newsHeld
	// now: answer at once, with a record made for this.
	now bool
}

// newsHeld is what the asker has of a server's news: the sum of its state, and which
// record is the newest.
type newsHeld struct{ state, record [16]byte }

func (r watchRequest) encode() [requestSize]byte {
	var b [requestSize]byte
	copy(b[:3], watchMagic[:])
	b[3] = protocolVersion
	copy(b[4:20], r.have.state[:])
	copy(b[20:36], r.have.record[:])
	if r.now {
		b[36] = 1
	}
	return b
}

func decodeWatchRequest(b [requestSize]byte) watchRequest {
	return watchRequest{have: newsHeld{state: [16]byte(b[4:20]), record: [16]byte(b[20:36])}, now: b[36] == 1}
}

func decodeMapRequest(b [requestSize]byte) mapRequest {
	return mapRequest{
		have:    binary.BigEndian.Uint64(b[4:]),
		version: binary.BigEndian.Uint64(b[12:]),
		size:    binary.BigEndian.Uint64(b[20:]),
	}
}
