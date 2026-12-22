package transport

import (
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"unsafe"

	"golang.org/x/net/ipv4"
	"golang.org/x/sys/unix"
)

const (
	// readMessages is how many messages one read takes, each a datagram or a run
	// of them the kernel joined (UDP_GRO).
	readMessages = 8
	// maxSegments and maxRunBytes bound a run the kernel splits (UDP_SEGMENT).
	maxSegments = 64
	maxRunBytes = 65000
)

type udpConn struct {
	*net.UDPConn
	// batches works for IPv6 too: only its socket options are IPv4's.
	batches *ipv4.PacketConn
	msgs    []ipv4.Message
	read    []Datagram
	// tooLong is held while the socket lets the kernel fragment.
	tooLong sync.Mutex
}

// NewBatchConn owns c from then on.
func NewBatchConn(c *net.UDPConn) BatchConn {
	u := &udpConn{UDPConn: c, batches: ipv4.NewPacketConn(c), msgs: make([]ipv4.Message, readMessages)}
	for i := range u.msgs {
		u.msgs[i].Buffers = [][]byte{make([]byte, maxUDPPayload)}
		u.msgs[i].OOB = make([]byte, unix.CmsgSpace(4))
	}
	// A kernel without it hands over each datagram as its own message.
	u.set(unix.IPPROTO_UDP, unix.UDP_GRO, 1)
	// By default (WANT) the datagrams of a run would go without DF, unlike those
	// sent alone.
	u.set(unix.IPPROTO_IP, unix.IP_MTU_DISCOVER, unix.IP_PMTUDISC_DO)
	return u
}

func (u *udpConn) set(level, option, value int) {
	if raw, err := u.SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) { _ = unix.SetsockoptInt(int(fd), level, option, value) })
	}
}

func (u *udpConn) ReadBatch() ([]Datagram, error) {
	n, err := u.batches.ReadBatch(u.msgs, 0)
	if err != nil {
		return nil, err
	}
	u.read = u.read[:0]
	for _, m := range u.msgs[:n] {
		b := m.Buffers[0][:m.N]
		size := joinedSize(m.OOB[:m.NN])
		for size > 0 && len(b) > size {
			u.read = append(u.read, Datagram{b[:size:size], m.Addr})
			b = b[size:]
		}
		u.read = append(u.read, Datagram{b, m.Addr})
	}
	return u.read, nil
}

// joinedSize is the size of each datagram of a run the kernel joined, the last
// maybe shorter, or 0 for one that came alone.
func joinedSize(oob []byte) int {
	if len(oob) == 0 {
		return 0
	}
	h, data, _, err := unix.ParseOneSocketControlMessage(oob)
	if err != nil || h.Level != unix.IPPROTO_UDP || h.Type != unix.UDP_GRO || len(data) < 4 {
		return 0
	}
	return int(binary.NativeEndian.Uint32(data))
}

var writePool = sync.Pool{New: func() any { return new([]ipv4.Message) }}

func (u *udpConn) WriteBatch(ds [][]byte, to net.Addr) error { return u.write(ds, to, true) }

func (u *udpConn) write(ds [][]byte, to net.Addr, runs bool) (last error) {
	mp := writePool.Get().(*[]ipv4.Message)
	defer func() {
		clear((*mp)[:cap(*mp)]) // they hold the caller's buffers
		writePool.Put(mp)
	}()
	for len(ds) > 0 {
		msgs := (*mp)[:0]
		for rest := ds; len(rest) > 0; {
			m := ipv4.Message{Addr: to}
			n := 1
			if runs {
				n = runOf(rest)
			}
			if n > 1 {
				m.OOB = splitInto(len(rest[0]))
			}
			m.Buffers, rest = rest[:n], rest[n:]
			msgs = append(msgs, m)
		}
		*mp = msgs
		n, err := u.batches.WriteBatch(msgs, 0)
		if err == nil {
			for _, m := range msgs[:n] {
				ds = ds[len(m.Buffers):]
			}
			last = nil
			continue
		}
		if errors.Is(err, net.ErrClosed) {
			return err
		}
		// The first message was refused. A run may be only because the kernel, the
		// device or the path's MTU won't have it split.
		first := len(msgs[0].Buffers)
		switch last = err; {
		case first > 1:
			last = u.write(ds[:first], to, false)
		case errors.Is(err, unix.EMSGSIZE):
			last = u.writeFragmented(ds[0], to)
		}
		ds = ds[first:]
	}
	return last
}

// writeFragmented sends d as a socket does by default: in fragments if it is longer
// than the kernel knows the path to carry. A run written meanwhile only lacks DF.
func (u *udpConn) writeFragmented(d []byte, to net.Addr) (err error) {
	u.tooLong.Lock()
	defer u.tooLong.Unlock()
	u.set(unix.IPPROTO_IP, unix.IP_MTU_DISCOVER, unix.IP_PMTUDISC_WANT)
	defer u.set(unix.IPPROTO_IP, unix.IP_MTU_DISCOVER, unix.IP_PMTUDISC_DO)
	if to == nil {
		_, err = u.Write(d)
	} else {
		_, err = u.WriteTo(d, to)
	}
	return err
}

// runOf is how many datagrams from the first on the kernel can split from one
// message: all of one size but the last, which may be shorter.
func runOf(ds [][]byte) int {
	size, total := len(ds[0]), len(ds[0])
	n := 1
	for n < min(len(ds), maxSegments) && len(ds[n-1]) == size && len(ds[n]) > 0 && len(ds[n]) <= size && total+len(ds[n]) <= maxRunBytes {
		total += len(ds[n])
		n++
	}
	return n
}

func splitInto(size int) []byte {
	oob := make([]byte, unix.CmsgSpace(2))
	h := (*unix.Cmsghdr)(unsafe.Pointer(&oob[0]))
	h.Level, h.Type = unix.IPPROTO_UDP, unix.UDP_SEGMENT
	h.SetLen(unix.CmsgLen(2))
	binary.NativeEndian.PutUint16(oob[unix.CmsgLen(0):], uint16(size))
	return oob
}
