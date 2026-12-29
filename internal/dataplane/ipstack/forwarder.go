//go:build !windows

package ipstack

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// oneSided is how long a connection that one end has closed waits for the other.
const oneSided = 5 * time.Minute

// Options are a [Forwarder]'s. Goes, Target and Owner are asked while the forwarder is locked.
type Options struct {
	MTU uint32
	// Out gets what goes back to those who sent, for as long as the call lasts.
	Out func(packet []byte)
	// Goes is whether a socket may be opened to t.
	Goes func(t Target) bool
	// Target is what an address stands for, and nil where each is only itself.
	Target func(to netip.Addr) (t Target, stands bool)
	// Owner is whose an address that sends is, and not ok for nobody's. With nil they're one's.
	Owner func(from netip.Addr) (owner netip.Addr, ok bool)
	// Control is a [net.Dialer]'s, for each socket.
	Control func(network, address string, c syscall.RawConn) error
	// Connections are TCP's, those that wait for the far end's answer included: one more is
	// refused. Sockets are UDP's and ping's: one more takes the place of the longest unused.
	Connections, Sockets Bound
	// Buffer is what a TCP connection may hold in each direction besides its socket.
	Buffer int
	// KeepAlive is how long a TCP connection is silent before its sender is asked whether it's
	// there still, 0 for never.
	KeepAlive time.Duration
}

// Bound is of all, and of one owner's.
type Bound struct{ All, One int }

// Target is what a packet is for: an address, or a name that has it.
type Target struct {
	Name string
	At   netip.Addr
}

// Forwarder opens what packets ask for by sockets of this process. A connection is answered as
// the far end answers, or refused where there is no way to it. A UDP port has one socket whatever
// it sends to, as behind a NAT that lets programs find each other, and so has a ping; but each
// address that stands for another has one of its own.
type Forwarder struct {
	Stack *Stack
	Options

	mu      sync.Mutex
	closed  bool
	open    map[*connection]struct{}
	sockets map[port]*socket
}

type connection struct {
	Target
	from, owner netip.Addr
	end         context.CancelFunc
}

func NewForwarder(o Options) (*Forwarder, error) {
	s, err := New(o.MTU, o.Out)
	if err != nil {
		return nil, err
	}
	f := &Forwarder{Stack: s, Options: o, open: map[*connection]struct{}{}, sockets: map[port]*socket{}}
	send := tcpip.TCPSendBufferSizeRangeOption{Min: 4 << 10, Default: o.Buffer, Max: o.Buffer}
	receive := tcpip.TCPReceiveBufferSizeRangeOption{Min: 4 << 10, Default: o.Buffer, Max: o.Buffer}
	wait := tcpip.TCPTimeWaitTimeoutOption(time.Second) // no segment is late on the way to a sender
	_ = s.SetTransportProtocolOption(tcp.ProtocolNumber, &send)
	_ = s.SetTransportProtocolOption(tcp.ProtocolNumber, &receive)
	_ = s.SetTransportProtocolOption(tcp.ProtocolNumber, &wait)
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, tcp.NewForwarder(s.Stack, o.Buffer, 2*o.Connections.All, f.connect).HandlePacket)
	return f, nil
}

// goes holds mu.
func (f *Forwarder) goes(t Target) bool {
	return !f.closed && t.At.IsValid() && !t.At.Is4In6() && f.Goes(t)
}

func (f *Forwarder) targetOf(to netip.Addr) (t Target, stands bool) {
	if f.Target != nil {
		return f.Target(to)
	}
	return Target{At: to}, false
}

func (f *Forwarder) ownerOf(from netip.Addr) (netip.Addr, bool) {
	if f.Owner != nil {
		return f.Owner(from)
	}
	return netip.Addr{}, true
}

// Recheck ends what may not go any more. The packets of a socket are asked for one by one, but
// for a target's that an address stands for, which keeps the one it began with.
func (f *Forwarder) Recheck() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for c := range f.open {
		if owner, ok := f.ownerOf(c.from); !ok || owner != c.owner || !f.goes(c.Target) {
			c.end()
		}
	}
	for at, s := range f.sockets {
		if owner, ok := f.ownerOf(at.Addr()); !ok || owner != s.owner || at.stands.IsValid() && !f.goes(s.Target) {
			f.endSocket(at)
		}
	}
}

// EndAll is for another network: the sockets are of the last.
func (f *Forwarder) EndAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for c := range f.open {
		c.end()
	}
	for at := range f.sockets {
		f.endSocket(at)
	}
}

func (f *Forwarder) Close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	f.EndAll()
	f.Stack.Close() // without a wait: a connection that is opening now ends by itself
}

// Take is false for what goes nowhere from here: what may not, and what is neither TCP, UDP nor
// a ping, fragments included.
func (f *Forwarder) Take(packet []byte) bool {
	of, _, ok := FlowOf(packet)
	if !ok {
		of, ok = PingOf(packet, false)
	}
	if !ok {
		return false
	}
	if of.Protocol != TCP {
		return f.send(of, packet)
	}
	f.mu.Lock()
	t, _ := f.targetOf(of.To.Addr())
	goes := f.goes(t)
	f.mu.Unlock()
	if goes {
		f.Stack.Take(packet)
	}
	return goes
}

// Refuse resets a TCP connection, unless it may go and opens so, and drops the rest.
func (f *Forwarder) Refuse(packet []byte) {
	if of, _, ok := FlowOf(packet); ok && of.Protocol == TCP {
		f.Stack.Take(packet)
	}
}

// Len is how many connections and sockets there are.
func (f *Forwarder) Len() (connections, sockets int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.open), len(f.sockets)
}

// admit is false for a connection that may not go, or is one too many.
func (f *Forwarder) admit(c *connection) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	owner, ok := f.ownerOf(c.from)
	if !ok || !f.goes(c.Target) || len(f.open) >= f.Connections.All {
		return false
	}
	of := 0
	for o := range f.open {
		if o.owner == owner {
			of++
		}
	}
	if of >= f.Connections.One {
		return false
	}
	c.owner = owner
	f.open[c] = struct{}{}
	return true
}

func (f *Forwarder) connect(r *tcp.ForwarderRequest) {
	id := r.ID()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	to := addrPort(id.LocalAddress, id.LocalPort)
	t, _ := f.targetOf(to.Addr())
	c := &connection{Target: t, from: addrPort(id.RemoteAddress, 0).Addr(), end: cancel}
	if !f.admit(c) {
		r.Complete(true)
		return
	}
	defer func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.open, c)
	}()
	// Without keepalives: they are for the sender to ask for.
	conn, err := (&net.Dialer{KeepAlive: -1, Control: f.Control}).DialContext(ctx, "tcp", netip.AddrPortFrom(c.At, to.Port()).String())
	if err != nil {
		r.Complete(!errors.Is(err, unix.ETIMEDOUT)) // after so long the sender has given up as well
		return
	}
	far := conn.(*net.TCPConn)
	defer func() { _ = far.Close() }()
	var wq waiter.Queue
	ep, terr := r.CreateEndpoint(&wq)
	r.Complete(terr != nil)
	if terr != nil {
		_ = far.SetLinger(0)
		return
	}
	if f.KeepAlive > 0 {
		idle := tcpip.KeepaliveIdleOption(f.KeepAlive)
		_ = ep.SetSockOpt(&idle)
		ep.SocketOptions().SetKeepAlive(true)
	}
	near := gonet.NewTCPConn(&wq, ep)
	defer func() { _ = near.Close() }()
	reset := func() {
		ep.Abort()
		_ = far.SetLinger(0)
		_ = far.Close()
	}
	defer context.AfterFunc(ctx, reset)()
	pass(near, far, reset)
}

type halfCloser interface {
	net.Conn
	CloseWrite() error
}

// pass returns once both ends have closed, or one has failed, which is a reset for the other.
func pass(near, far halfCloser, reset func()) {
	var oneClosed atomic.Bool
	carry := func(to, from halfCloser) {
		b := make([]byte, 16<<10)
		for {
			if oneClosed.Load() {
				_ = from.SetReadDeadline(time.Now().Add(oneSided))
			}
			n, err := from.Read(b)
			if n > 0 {
				if _, werr := to.Write(b[:n]); werr != nil {
					err = werr
				}
			}
			if errors.Is(err, io.EOF) {
				oneClosed.Store(true)
				_ = to.SetReadDeadline(time.Now().Add(oneSided)) // it may be reading by now
				err = to.CloseWrite()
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
	both.Go(func() { carry(near, far) })
	carry(far, near)
	both.Wait()
}
