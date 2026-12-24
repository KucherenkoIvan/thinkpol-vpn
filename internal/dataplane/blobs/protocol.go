package blobs

import (
	"encoding/binary"
	"errors"
)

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
	// statusBadRequest: malformed, or the offset is past the blob's end.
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

var errBadRequest = errors.New("blobs: malformed request")

func decodeRequest(b [requestSize]byte) (request, error) {
	if [3]byte(b[:3]) != requestMagic || b[3] != protocolVersion {
		return request{}, errBadRequest
	}
	return request{sha256: [32]byte(b[4:36]), offset: binary.BigEndian.Uint64(b[36:])}, nil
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

// watchRequest is a request's size too. have is the SHA-256 of the news the asker
// has, zeros for none.
type watchRequest struct{ have [32]byte }

func (r watchRequest) encode() [requestSize]byte {
	var b [requestSize]byte
	copy(b[:3], watchMagic[:])
	b[3] = protocolVersion
	copy(b[4:36], r.have[:])
	return b
}

func decodeWatchRequest(b [requestSize]byte) (watchRequest, bool) {
	return watchRequest{have: [32]byte(b[4:36])}, [3]byte(b[:3]) == watchMagic && b[3] == protocolVersion
}

func decodeMapRequest(b [requestSize]byte) (mapRequest, bool) {
	return mapRequest{
		have:    binary.BigEndian.Uint64(b[4:]),
		version: binary.BigEndian.Uint64(b[12:]),
		size:    binary.BigEndian.Uint64(b[20:]),
	}, [3]byte(b[:3]) == mapMagic && b[3] == protocolVersion
}
