package android

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

const (
	// maxConnections is TCP's, those that wait for the far end's answer included. One more
	// is refused.
	maxConnections = 1024
	// tcpBuffer is what one connection may hold in each direction besides the sockets.
	tcpBuffer = 128 << 10
	// oneSided is how long a connection that one end has closed waits for the other.
	oneSided = 5 * time.Minute
)

// direct opens what the rules send direct though Android has left it in the VPN: this process
// is outside, so its sockets leave by the phone's own network. It is one VPN's: its end closes
// everything, and nothing opens by an answer that was given for that VPN.
//
// An app's connection is answered as the far end answers, or refused where there is no way to
// it. A UDP port has one socket whatever it sends to, as behind a NAT that lets apps find each
// other, and so has a ping.
type direct struct {
	stack *ipStack
	out   func(packet []byte)

	mu      sync.Mutex
	closed  bool
	set     *lists.Set
	open    map[*connection]struct{}
	sockets map[port]*socket
}

type connection struct {
	flow flow
	end  context.CancelFunc
}

func newDirect(set *lists.Set, out func(packet []byte)) (*direct, error) {
	s, err := newStack(out)
	if err != nil {
		return nil, err
	}
	o := &direct{stack: s, out: out, set: set, open: map[*connection]struct{}{}, sockets: map[port]*socket{}}
	send := tcpip.TCPSendBufferSizeRangeOption{Min: 4 << 10, Default: tcpBuffer, Max: tcpBuffer}
	receive := tcpip.TCPReceiveBufferSizeRangeOption{Min: 4 << 10, Default: tcpBuffer, Max: tcpBuffer}
	wait := tcpip.TCPTimeWaitTimeoutOption(time.Second) // no segment is late on the way to an app
	_ = s.s.SetTransportProtocolOption(tcp.ProtocolNumber, &send)
	_ = s.s.SetTransportProtocolOption(tcp.ProtocolNumber, &receive)
	_ = s.s.SetTransportProtocolOption(tcp.ProtocolNumber, &wait)
	s.s.SetTransportProtocolHandler(tcp.ProtocolNumber, tcp.NewForwarder(s.s, tcpBuffer, 2*maxConnections, o.connect).HandlePacket)
	return o, nil
}

// goes is whether a connection goes direct. It holds mu.
func (o *direct) goes(f flow) bool {
	return !o.closed && !f.to.Addr().Is4In6() && o.set.Contains(f.to.Addr())
}

// change ends the connections that go direct no more. A socket's packets are asked for one by
// one.
func (o *direct) change(set *lists.Set) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.set = set
	for c := range o.open {
		if !o.goes(c.flow) {
			c.end()
		}
	}
}

// endAll is for another network: the sockets are of the last.
func (o *direct) endAll() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for c := range o.open {
		c.end()
	}
	for at := range o.sockets {
		o.endSocket(at)
	}
}

func (o *direct) close() {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
	o.endAll()
	o.stack.s.Close() // without a wait: a connection that is opening now ends by itself
}

// take is false for what the engine gets: it drops what is direct and neither TCP, UDP nor a
// ping, fragments included.
func (o *direct) take(packet []byte) bool {
	f, _, ok := flowOf(packet)
	if !ok {
		f, ok = pingOf(packet)
	}
	if !ok {
		return false
	}
	o.mu.Lock()
	goes := o.goes(f)
	if goes && f.protocol != tcpProtocol {
		o.send(f, payloadOf(f.protocol, packet))
	}
	o.mu.Unlock()
	if goes && f.protocol == tcpProtocol {
		o.stack.take(packet)
	}
	return goes
}

func (o *direct) connect(r *tcp.ForwarderRequest) {
	id := r.ID()
	c := &connection{flow: flow{tcpProtocol, addrPort(id.RemoteAddress, id.RemotePort), addrPort(id.LocalAddress, id.LocalPort)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.end = cancel
	o.mu.Lock()
	ok := o.goes(c.flow) && len(o.open) < maxConnections
	if ok {
		o.open[c] = struct{}{}
	}
	o.mu.Unlock()
	if !ok {
		r.Complete(true)
		return
	}
	defer func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		delete(o.open, c)
	}()
	// Without keepalives: they are for an app to ask for, and wake the phone.
	conn, err := (&net.Dialer{KeepAlive: -1}).DialContext(ctx, "tcp", c.flow.to.String())
	if err != nil {
		r.Complete(!errors.Is(err, unix.ETIMEDOUT)) // after so long the app has given up as well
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
