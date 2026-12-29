//go:build !windows

package ipstack

import (
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"
)

const (
	// oneSided is how long a connection that one end has closed waits for the other.
	oneSided = 5 * time.Minute
	// lastAck is how long the sender has to acknowledge the end of one that both have.
	lastAck = 30 * time.Second

	maxBuffer = 4 << 20
	maxCarry  = 64 << 10
	// quick is the round trip up to which a connection is as fast as maxBuffer allows.
	quick = 300 * time.Millisecond
	// A segment of less than small takes more memory than its data, which is all that the
	// stack counts of what it sends. 2*fewSmall may wait for the sender.
	small, fewSmall = 1 << 10, 16
)

// grow is whether what c holds in one direction may double.
func (f *Forwarder) grow(c *connection, buffer int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	more := buffer + buffer/8
	all, one := more, more
	for o := range f.open {
		all += o.grown
		if o.owner == c.owner {
			one += o.grown
		}
	}
	if 2*buffer > maxBuffer || all > f.Spare.All || one > f.Spare.One {
		return false
	}
	c.grown += more
	return true
}

type halfCloser interface {
	net.Conn
	CloseWrite() error
}

// lane is one direction of a connection.
type lane struct {
	from, to halfCloser
	buffer   int
	// grow doubles the buffer, or is false.
	grow func(buffer int) bool
	// wrote is told of each write, and may wait.
	wrote func(n int)
}

// lanes are up, from the sender, and down. Of a buffer the stack may fill half with data: the
// rest is what the segments take besides.
func (f *Forwarder) lanes(c *connection, ep *tcp.Endpoint, near, far halfCloser) (up, down lane) {
	receive := func(buffer int) { ep.SocketOptions().SetReceiveBufferSize(int64(buffer), true) }
	send := func(buffer int) { ep.SocketOptions().SetSendBufferSize(int64(buffer/2), true) }
	growing := func(set func(int)) func(int) bool {
		set(f.Buffer) // from here on the stack changes nothing by itself
		return func(buffer int) bool {
			if !f.grow(c, buffer) {
				return false
			}
			set(2 * buffer)
			return true
		}
	}
	return lane{near, far, f.Buffer, growing(receive), func(int) {}}, lane{far, near, f.Buffer, growing(send), waitForSmall(ep)}
}

// pass returns once both ends have closed, or one has failed, which is a reset for the other.
func pass(up, down lane, reset func()) {
	var oneClosed atomic.Bool
	carry := func(l lane) {
		b := make([]byte, l.buffer/8)
		moved, since := 0, time.Now()
		for {
			if oneClosed.Load() {
				_ = l.from.SetReadDeadline(time.Now().Add(oneSided))
			}
			n, err := l.from.Read(b)
			if n > 0 {
				if _, werr := l.to.Write(b[:n]); werr != nil {
					err = werr
				}
				l.wrote(n)
			}
			if moved += n; moved >= l.buffer/2 {
				now := time.Now()
				if now.Sub(since) < quick && l.grow(l.buffer) {
					l.buffer *= 2
					b = make([]byte, min(l.buffer/8, maxCarry))
				}
				moved, since = 0, now
			}
			if errors.Is(err, io.EOF) {
				oneClosed.Store(true)
				_ = l.to.SetReadDeadline(time.Now().Add(oneSided)) // it may be reading by now
				err = l.to.CloseWrite()
				if err == nil {
					return
				}
			}
			if err != nil {
				reset()
				return
			}
		}
	}
	var both sync.WaitGroup
	both.Go(func() { carry(down) })
	carry(up)
	both.Wait()
}

// ended is whether the sender has acknowledged all, or is gone: until then its data is held.
func ended(ep *tcp.Endpoint) bool {
	switch tcp.EndpointState(ep.State()) {
	case tcp.StateFinWait1, tcp.StateClosing, tcp.StateLastAck:
		return false
	}
	return true
}

// waitForSmall returns what to call after each write to ep.
func waitForSmall(ep *tcp.Endpoint) func(n int) {
	since, count := 0, 0 // bytes and small writes, of which those before are acknowledged or half of what may wait
	return func(n int) {
		since += n
		if n < small {
			count++
		}
		if count < fewSmall {
			return
		}
		for wait := time.Millisecond; !acknowledged(ep, since); wait = min(2*wait, 100*time.Millisecond) {
			time.Sleep(wait)
		}
		since, count = 0, 0
	}
}

// acknowledged is whether the sender has acknowledged all but the last n bytes. The stack says
// only whether there is room to write.
func acknowledged(ep *tcp.Endpoint, n int) bool {
	ep.LockUser()
	defer ep.UnlockUser()
	o := ep.SocketOptions()
	defer o.SetSendBufferSize(o.GetSendBufferSize(), false)
	o.SetSendBufferSize(int64(n)+1, false)
	return ep.Readiness(waiter.WritableEvents) != 0
}
