//go:build unix

package reality

import (
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"time"
)

// targetReset waits on c, whose FIN was read, until its peer resets it (true) or it
// ends otherwise (false). Reading past a FIN returns at once, so it waits on the
// descriptor: a reset is a new event on it. Linux keeps reading EOF after the FIN even
// once reset, so the socket's pending error is what tells (EPIPE there, the reset
// coming in CLOSE_WAIT).
func targetReset(c net.Conn) bool {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return false
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return false
	}
	var reset bool
	var b [1]byte
	_ = rc.Read(func(fd uintptr) bool {
		n, err := syscall.Read(int(fd), b[:])
		if err == nil && n == 0 {
			if e, gerr := syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_ERROR); gerr == nil && e != 0 {
				err = syscall.Errno(e)
			}
		}
		switch {
		case errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.EINTR), err == nil && n == 0:
			return false
		case err != nil:
			reset = isReset(err)
		}
		return true
	})
	return reset
}

// writeRearming writes p, each write(2) that makes progress re-arming the write
// deadline, as nginx's send_timeout does: one deadline for all of p would cut a slow
// reader that keeps reading. Capping each write instead would be exact only below the
// share of the send buffer whose freeing wakes a writer (a third on Linux), and the
// kernel resizes that buffer as it goes. Cancel a write by closing c, not by a
// deadline: the next progress would overwrite it.
func (c *idleConn) writeRearming(p []byte) (int, error) {
	sc, ok := c.Conn.(syscall.Conn)
	if !ok {
		return writeRearmingByDeadline(c.Conn, p, c.writeTimeout)
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return writeRearmingByDeadline(c.Conn, p, c.writeTimeout)
	}
	_ = c.SetWriteDeadline(time.Now().Add(c.writeTimeout))
	written := 0
	var werr error
	err = rc.Write(func(fd uintptr) bool {
		c.stalled.Store(false)
		for written < len(p) {
			n, err := c.write(int(fd), p[written:])
			switch {
			case n > 0:
				written += n
				_ = c.SetWriteDeadline(time.Now().Add(c.writeTimeout))
			case errors.Is(err, syscall.EINTR):
			case errors.Is(err, syscall.EAGAIN):
				c.stalled.Store(true) // before noWaiting is read: stopWaiting does the reverse
				if c.noWaiting.Load() {
					werr = syscall.ECONNRESET
					return true
				}
				return false
			case err != nil:
				werr = os.NewSyscallError("write", err)
				return true
			default:
				werr = io.ErrShortWrite
				return true
			}
		}
		return true
	})
	if werr == nil {
		werr = err
	}
	return written, werr
}

// write takes the peer's reset, if there is one, from a Read beside it, which waits here
// to learn that.
func (c *idleConn) write(fd int, p []byte) (int, error) {
	c.taking.Lock()
	defer c.taking.Unlock()
	n, err := syscall.Write(fd, p)
	if errors.Is(err, syscall.ECONNRESET) {
		c.reset.Store(true)
	}
	return n, err
}
