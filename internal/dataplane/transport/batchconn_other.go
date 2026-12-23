//go:build !linux

package transport

import "net"

type udpConn struct {
	*net.UDPConn
	buf []byte
}

// NewBatchConn owns c from then on. Datagrams go one at a time.
func NewBatchConn(c *net.UDPConn) BatchConn {
	_ = c.SetReadBuffer(receiveBuffer) // refused past the system's limit: the default stays
	return &udpConn{UDPConn: c, buf: make([]byte, maxUDPPayload)}
}

func (u *udpConn) ReadBatch() ([]Datagram, error) {
	n, from, err := u.ReadFrom(u.buf)
	if err != nil {
		return nil, err
	}
	return []Datagram{{u.buf[:n], from}}, nil
}

func (u *udpConn) WriteBatch(ds [][]byte, to net.Addr) (last error) {
	for _, d := range ds {
		if to == nil {
			_, last = u.Write(d)
		} else {
			_, last = u.WriteTo(d, to)
		}
	}
	return last
}
