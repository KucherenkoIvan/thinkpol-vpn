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

// receiveBuffer rides out the moments the reader isn't scheduled. Linux keeps twice
// what is asked for and counts 2.3 KB for a full-size datagram, so it holds about
// 900 of them: 35 ms at 300 Mbit/s. A reader that can't keep up adds what the
// buffer holds as delay before anything is dropped, never more than its 2 MiB: 55 ms
// at 300 Mbit/s, 170 ms at 100.
const receiveBuffer = 1 << 20

// maxUDPPayload is also the most the kernel joins into one read.
const maxUDPPayload = 65535
