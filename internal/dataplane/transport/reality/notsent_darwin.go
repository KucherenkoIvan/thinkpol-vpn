package reality

import (
	"errors"
	"net"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// unsentGiveUp ends a wait whose notification never came. A wait the bound justifies
// is one record at the link's rate and an ack, at most a peer's delayed one (200 ms).
const unsentGiveUp = 250 * time.Millisecond

// unsentGate makes a link's writer keep to TCP_NOTSENT_LOWAT, which on macOS decides
// when a socket polls writable but doesn't stop a write. It waits on a descriptor of
// its own: a wait holds its descriptor's write lock, which on the connection's would
// hold back TLS's other writes (close_notify, a key update's reply).
type unsentGate struct {
	file   *os.File // nil: no bound
	raw    syscall.RawConn
	giveUp time.Duration
}

func newUnsentGate(c net.Conn) (unsentGate, error) {
	tcp, ok := c.(*net.TCPConn)
	if !ok {
		return unsentGate{}, errors.New("not a TCP connection")
	}
	f, err := tcp.File()
	if err != nil {
		return unsentGate{}, err
	}
	raw, err := f.SyscallConn()
	if err != nil {
		_ = f.Close()
		return unsentGate{}, err
	}
	return unsentGate{f, raw, unsentGiveUp}, nil
}

// wait returns once the socket's unsent bytes are within its bound, it failed, close
// was called, or giveUp passed.
func (g unsentGate) wait() {
	if g.file == nil {
		return
	}
	var ready bool
	if err := g.raw.Control(func(fd uintptr) { ready = pollsWritable(fd) }); err != nil || ready {
		return
	}
	_ = g.file.SetWriteDeadline(time.Now().Add(g.giveUp))
	_ = g.raw.Write(pollsWritable)
}

// pollsWritable is true for a failed socket too: the write reports why.
func pollsWritable(fd uintptr) bool {
	n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}, 0)
	return n > 0 || err != nil
}

func (g unsentGate) close() {
	if g.file != nil {
		_ = g.file.Close()
	}
}
