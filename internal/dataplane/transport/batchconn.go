package transport

import "net"

// Datagram is what a BatchConn read.
type Datagram struct {
	B    []byte
	From net.Addr
}

// BatchConn is a datagram socket that moves the datagrams already there together,
// and never waits for more.
type BatchConn interface {
	// ReadBatch waits for one datagram and returns it with those behind it, in
	// order, valid until the next call. It is for one reader at a time.
	ReadBatch() ([]Datagram, error)
	// WriteBatch writes ds in order to one address, nil on a connected socket. A
	// datagram the socket refuses is lost alone, as on the network; the error is
	// the last one's.
	WriteBatch(ds [][]byte, to net.Addr) error
	LocalAddr() net.Addr
	Close() error
}

// maxUDPPayload is also the most the kernel joins into one read.
const maxUDPPayload = 65535
