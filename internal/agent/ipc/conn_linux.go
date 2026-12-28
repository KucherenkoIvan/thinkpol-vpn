//go:build linux

package ipc

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Conn is one end of a socket between a server's processes. Send and TrySend are safe
// for concurrent use; Receive is for one reader at a time.
type Conn struct {
	c   *net.UnixConn
	raw syscall.RawConn

	rmu sync.Mutex
	buf []byte
	oob []byte

	wmu sync.Mutex // SendTimeout's deadline
}

// SocketBuffer has room for about a thousand full-size forwarded datagrams, so
// a burst rides out a worker's scheduling delay instead of being dropped.
const SocketBuffer = 2 << 20

// NewPair makes both ends of a socket.
func NewPair() (ends [2]*os.File, err error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return ends, fmt.Errorf("ipc: socketpair: %w", err)
	}
	for i, fd := range fds {
		setBuffers(fd, SocketBuffer)
		ends[i] = os.NewFile(uintptr(fd), "ipc")
	}
	return ends, nil
}

// NewChild makes a child's control socket. Pass the file as its first
// exec.Cmd.ExtraFiles (ControlFD) and close it once the child started.
func NewChild() (*Conn, *os.File, error) {
	ends, err := NewPair()
	if err != nil {
		return nil, nil, err
	}
	c, err := FromFile(ends[0])
	_ = ends[0].Close()
	if err != nil {
		_ = ends[1].Close()
		return nil, nil, err
	}
	return c, ends[1], nil
}

// FromFD takes the descriptor over.
func FromFD(fd int, name string) (*Conn, error) {
	f := os.NewFile(uintptr(fd), name)
	if f == nil {
		return nil, fmt.Errorf("ipc: no %s socket", name)
	}
	defer func() { _ = f.Close() }()
	return FromFile(f)
}

// FromFile duplicates the descriptor; the caller closes f.
func FromFile(f *os.File) (*Conn, error) {
	typ, err := unix.GetsockoptInt(int(f.Fd()), unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil {
		return nil, fmt.Errorf("ipc: %s is not a socket: %w", f.Name(), err)
	}
	if typ != unix.SOCK_SEQPACKET {
		return nil, fmt.Errorf("ipc: %s is not a SOCK_SEQPACKET socket", f.Name())
	}
	nc, err := net.FileConn(f)
	if err != nil {
		return nil, fmt.Errorf("ipc: %w", err)
	}
	uc, ok := nc.(*net.UnixConn)
	if !ok {
		_ = nc.Close()
		return nil, fmt.Errorf("ipc: %s is not a Unix socket", f.Name())
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		_ = uc.Close()
		return nil, fmt.Errorf("ipc: %w", err)
	}
	return &Conn{
		c:   uc,
		raw: raw,
		buf: make([]byte, MaxMessageSize+1), // +1 tells a full message from a truncated one
		oob: make([]byte, unix.CmsgSpace(4*MaxFiles)),
	}, nil
}

func (m Message) marshal() ([]byte, []byte, error) {
	if 1+len(m.Payload) > MaxMessageSize {
		return nil, nil, fmt.Errorf("ipc: %v message of %d bytes is over %d", m.Kind, 1+len(m.Payload), MaxMessageSize)
	}
	if len(m.Files) > MaxFiles {
		return nil, nil, fmt.Errorf("ipc: %d files attached, at most %d", len(m.Files), MaxFiles)
	}
	b := make([]byte, 1+len(m.Payload))
	b[0] = byte(m.Kind)
	copy(b[1:], m.Payload)
	var oob []byte
	if len(m.Files) > 0 {
		fds := make([]int, len(m.Files))
		for i, f := range m.Files {
			fds[i] = int(f.Fd())
		}
		oob = unix.UnixRights(fds...)
	}
	return b, oob, nil
}

// The FORCE options go past the system's maximum but need CAP_NET_ADMIN.
func setBuffers(fd, size int) {
	for _, o := range [][2]int{{unix.SO_SNDBUFFORCE, unix.SO_SNDBUF}, {unix.SO_RCVBUFFORCE, unix.SO_RCVBUF}} {
		if unix.SetsockoptInt(fd, unix.SOL_SOCKET, o[0], size) != nil {
			_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, o[1], size)
		}
	}
}

// A peer that stops reading can't hold the sender up for longer than d.
func (c *Conn) SendTimeout(m Message, d time.Duration) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.c.SetWriteDeadline(time.Now().Add(d)); err != nil {
		return fmt.Errorf("ipc: send %v: %w", m.Kind, err)
	}
	defer func() { _ = c.c.SetWriteDeadline(time.Time{}) }()
	return c.Send(m)
}

// Send blocks for backpressure.
func (c *Conn) Send(m Message) error {
	b, oob, err := m.marshal()
	if err != nil {
		return err
	}
	_, _, err = c.c.WriteMsgUnix(b, oob, nil)
	runtime.KeepAlive(m.Files)
	if err != nil {
		return fmt.Errorf("ipc: send %v: %w", m.Kind, err)
	}
	return nil
}

// TrySend never blocks, because a stuck reader must not block the sender:
// a full send buffer is ErrFull.
func (c *Conn) TrySend(m Message) error {
	b, oob, err := m.marshal()
	if err != nil {
		return err
	}
	var sendErr error
	ctrlErr := c.raw.Write(func(fd uintptr) bool {
		sendErr = unix.Sendmsg(int(fd), b, oob, nil, unix.MSG_DONTWAIT)
		return true
	})
	runtime.KeepAlive(m.Files)
	if ctrlErr != nil {
		return fmt.Errorf("ipc: send %v: %w", m.Kind, ctrlErr)
	}
	if errors.Is(sendErr, unix.EAGAIN) || errors.Is(sendErr, unix.EWOULDBLOCK) {
		return ErrFull
	}
	if sendErr != nil {
		return fmt.Errorf("ipc: send %v: %w", m.Kind, sendErr)
	}
	return nil
}

// TrySendDatagrams drops them all if there is no room, as TrySend does.
func (c *Conn) TrySendDatagrams(m *Datagrams) error { return c.sendDatagrams(m, false) }

func (c *Conn) SendDatagrams(m *Datagrams) error { return c.sendDatagrams(m, true) }

func (c *Conn) sendDatagrams(m *Datagrams, block bool) error {
	var sendErr error
	ctrlErr := c.raw.Write(func(fd uintptr) bool {
		sendErr = unix.Sendmsg(int(fd), m.b, nil, nil, unix.MSG_DONTWAIT)
		// Returning false waits for writability and calls again.
		return !block || !errors.Is(sendErr, unix.EAGAIN)
	})
	if ctrlErr != nil {
		return fmt.Errorf("ipc: send %v: %w", KindDatagrams, ctrlErr)
	}
	if errors.Is(sendErr, unix.EAGAIN) {
		return ErrFull
	}
	if sendErr != nil {
		return fmt.Errorf("ipc: send %v: %w", KindDatagrams, sendErr)
	}
	return nil
}

// SendOnly has the kernel refuse whatever the other end sends from now on. A received
// descriptor can be a trap: closing a TCP connection's last one waits as long as its
// SO_LINGER says, and so does closing a socket with such a message unread.
func (c *Conn) SendOnly() error { return c.c.CloseRead() }

// Receive returns io.EOF when the other end is gone. Received descriptors are
// close-on-exec: ReadMsgUnix passes MSG_CMSG_CLOEXEC.
func (c *Conn) Receive() (Message, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	n, oobn, flags, _, err := c.c.ReadMsgUnix(c.buf, c.oob)
	files, ferr := parseRights(c.oob[:oobn])
	m := Message{Files: files}
	switch {
	case err != nil:
		m.CloseFiles()
		// A peer that closes with messages unread resets the socket.
		if errors.Is(err, io.EOF) || errors.Is(err, unix.ECONNRESET) {
			return Message{}, io.EOF
		}
		return Message{}, fmt.Errorf("ipc: receive: %w", err)
	case ferr != nil:
		m.CloseFiles()
		return Message{}, ferr
	case n == 0:
		m.CloseFiles()
		return Message{}, io.EOF
	case flags&unix.MSG_TRUNC != 0 || n > MaxMessageSize:
		m.CloseFiles()
		return Message{}, fmt.Errorf("%w: over %d bytes", ErrMalformed, MaxMessageSize)
	case flags&unix.MSG_CTRUNC != 0:
		m.CloseFiles()
		return Message{}, fmt.Errorf("%w: more than %d files attached", ErrMalformed, MaxFiles)
	}
	m.Kind = Kind(c.buf[0])
	m.Payload = append([]byte(nil), c.buf[1:n]...)
	return m, nil
}

// Each calls f with each message until the socket closes. It skips what is malformed:
// the other end may be taken over. f owns the message's files.
func (c *Conn) Each(f func(Message)) {
	for {
		m, err := c.Receive()
		switch {
		case err == nil:
			f(m)
		case !errors.Is(err, ErrMalformed):
			return
		}
	}
}

func parseRights(oob []byte) ([]*os.File, error) {
	if len(oob) == 0 {
		return nil, nil
	}
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil, fmt.Errorf("%w: control message: %w", ErrMalformed, err)
	}
	var files []*os.File
	var bad error
	for _, msg := range msgs {
		fds, err := unix.ParseUnixRights(&msg)
		if err != nil {
			bad = fmt.Errorf("%w: unexpected control message: %w", ErrMalformed, err)
			continue
		}
		for _, fd := range fds {
			files = append(files, os.NewFile(uintptr(fd), "ipc-received"))
		}
	}
	return files, bad
}

func (c *Conn) Close() error { return c.c.Close() }

// SealedFile holds a payload too large for one packet in a sealed memory file,
// never on disk.
func SealedFile(name string, data []byte) (*os.File, error) {
	fd, err := unix.MemfdCreate(name, unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, fmt.Errorf("memfd: %w", err)
	}
	f := os.NewFile(uintptr(fd), name)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return nil, err
	}
	if _, err := f.Seek(0, 0); err != nil {
		_ = f.Close()
		return nil, err
	}
	seals := unix.F_SEAL_SEAL | unix.F_SEAL_SHRINK | unix.F_SEAL_GROW | unix.F_SEAL_WRITE
	if _, err := unix.FcntlInt(f.Fd(), unix.F_ADD_SEALS, seals); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("seal memfd: %w", err)
	}
	return f, nil
}
