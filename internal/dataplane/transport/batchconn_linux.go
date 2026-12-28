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
	// splits is whether the kernel knows UDP_SEGMENT: one that doesn't would send a
	// run as one datagram.
	splits bool
	// whole is held to read by writes that set DF, to write by one that doesn't.
	whole sync.RWMutex
}

// NewBatchConn owns c from then on.
func NewBatchConn(c *net.UDPConn) BatchConn {
	u := &udpConn{UDPConn: c, batches: ipv4.NewPacketConn(c), msgs: make([]ipv4.Message, readMessages)}
	for i := range u.msgs {
		u.msgs[i].Buffers = [][]byte{make([]byte, maxUDPPayload)}
		u.msgs[i].OOB = make([]byte, unix.CmsgSpace(4))
	}
	GrowReceiveBuffer(c)
	u.control(func(fd int) {
		// A kernel without it hands over each datagram as its own message.
		_ = unix.SetsockoptInt(fd, unix.IPPROTO_UDP, unix.UDP_GRO, 1)
		_, err := unix.GetsockoptInt(fd, unix.IPPROTO_UDP, unix.UDP_SEGMENT)
		u.splits = err == nil
	})
	// By default (WANT) the datagrams of a run would go without DF, unlike those
	// sent alone.
	u.discoverMTU(unix.IP_PMTUDISC_DO)
	return u
}

// GrowReceiveBuffer is NewBatchConn's, for a process that has CAP_NET_ADMIN to call
// before it hands c to one that hasn't: FORCE goes past the system's limit with it, and
// without it a larger buffer stays as it is.
func GrowReceiveBuffer(c *net.UDPConn) {
	control(c, func(fd int) {
		if unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUFFORCE, receiveBuffer) == nil {
			return
		}
		if has, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF); err != nil || has < receiveBuffer {
			_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, receiveBuffer)
		}
	})
}

func (u *udpConn) control(f func(fd int)) { control(u.UDPConn, f) }

func control(c *net.UDPConn, f func(fd int)) {
	if raw, err := c.SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) { f(int(fd)) })
	}
}

// Dropped is how many datagrams the kernel dropped at the socket, mostly for want
// of room in its buffer. A run it had joined (UDP_GRO) counts as one.
func (u *udpConn) Dropped() uint64 {
	var info [unix.SK_MEMINFO_VARS]uint32
	size := uint32(unsafe.Sizeof(info))
	u.control(func(fd int) {
		_, _, _ = unix.Syscall6(unix.SYS_GETSOCKOPT, uintptr(fd), unix.SOL_SOCKET, unix.SO_MEMINFO,
			uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&size)), 0)
	})
	return uint64(info[unix.SK_MEMINFO_DROPS])
}

func (u *udpConn) discoverMTU(how int) {
	u.control(func(fd int) { _ = unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_MTU_DISCOVER, how) })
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

func (u *udpConn) WriteBatch(ds [][]byte, to net.Addr) (last error) {
	mp := writePool.Get().(*[]ipv4.Message)
	defer func() {
		clear(*mp) // they hold the caller's buffers
		writePool.Put(mp)
	}()
	*mp = (*mp)[:0]
	for len(ds) > 0 {
		m, n := ipv4.Message{Addr: to}, 1
		if u.splits {
			n = runOf(ds)
		}
		if n > 1 {
			m.OOB = splitInto(len(ds[0]))
		}
		m.Buffers, ds = ds[:n], ds[n:]
		*mp = append(*mp, m)
	}
	for msgs := *mp; len(msgs) > 0; {
		u.whole.RLock()
		n, err := u.batches.WriteBatch(msgs, 0)
		u.whole.RUnlock()
		if err == nil {
			msgs, last = msgs[n:], nil
			continue
		}
		if errors.Is(err, net.ErrClosed) {
			return err
		}
		// The first message was refused. A run may be only because the kernel, the
		// device or the path's MTU won't have it split.
		last = err
		if first := msgs[0].Buffers; len(first) > 1 || errors.Is(err, unix.EMSGSIZE) {
			last = u.writeEach(first, to)
		}
		msgs = msgs[1:]
	}
	return last
}

// writeEach writes ds one by one as a socket does by default: in fragments where one
// is longer than the kernel knows the path to carry.
func (u *udpConn) writeEach(ds [][]byte, to net.Addr) (last error) {
	u.whole.Lock()
	defer u.whole.Unlock()
	u.discoverMTU(unix.IP_PMTUDISC_WANT)
	defer u.discoverMTU(unix.IP_PMTUDISC_DO)
	for _, d := range ds {
		if to == nil {
			_, last = u.Write(d)
		} else {
			_, last = u.WriteTo(d, to)
		}
	}
	return last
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
