package android

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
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
// other, and so has a ping; but each site it sends to has one of its own.
type direct struct {
	stack *ipStack
	out   func(packet []byte)
	sites *dns.Sites

	mu     sync.Mutex
	closed bool
	ways
	open    map[*connection]struct{}
	sockets map[port]*socket
}

// ways are the rules: set is what goes direct by its address, and site where a connection to a
// site goes, nil while no rule is by name.
type ways struct {
	set  *lists.Set
	site func(name string, at netip.Addr) netmap.Action
}

// target is what an app's connection is for. name is a site's, and empty for an address.
type target struct {
	name string
	at   netip.Addr
}

type connection struct {
	target
	end context.CancelFunc
}

func newDirect(w ways, sites *dns.Sites, out func(packet []byte)) (*direct, error) {
	s, err := newStack(out)
	if err != nil {
		return nil, err
	}
	o := &direct{stack: s, out: out, sites: sites, ways: w, open: map[*connection]struct{}{}, sockets: map[port]*socket{}}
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
func (o *direct) goes(t target) bool {
	switch {
	case o.closed || !t.at.IsValid() || t.at.Is4In6():
		return false
	case t.name != "":
		return o.site != nil && o.site(t.name, t.at) == netmap.Direct
	}
	return o.set.Contains(t.at)
}

// targets are none for a site that isn't remembered.
func (o *direct) targets(to netip.Addr) []target {
	if !dns.IsSite(to) {
		return []target{{at: to}}
	}
	name, real := o.sites.At(to)
	out := make([]target, len(real))
	for i, a := range real {
		out[i] = target{name, a}
	}
	return out
}

// change ends the connections that go direct no more. A socket's packets are asked for one by
// one, but for a site's, which has the real address that it began with.
func (o *direct) change(w ways) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ways = w
	for c := range o.open {
		if !o.goes(c.target) {
			c.end()
		}
	}
	for at, s := range o.sockets {
		if at.site.IsValid() && !o.goes(s.target) {
			o.endSocket(at)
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
		f, ok = pingOf(packet, false)
	}
	if !ok {
		return false
	}
	if f.protocol != tcpProtocol {
		return o.send(f, packet)
	}
	o.mu.Lock()
	goes := o.goes(target{at: f.to.Addr()})
	o.mu.Unlock()
	if goes {
		o.stack.take(packet)
	}
	return goes
}

// refuse resets a TCP connection, unless it goes direct and opens so, and drops the rest.
func (o *direct) refuse(f flow, packet []byte) {
	if f.protocol == tcpProtocol {
		o.stack.take(packet)
	}
}

// wayTo is where a new connection to a site goes, by the first of its real addresses.
func (o *direct) wayTo(site netip.Addr) (target, netmap.Action) {
	all := o.targets(site)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.site == nil || len(all) == 0 {
		return target{}, netmap.Block
	}
	return all[0], o.site(all[0].name, all[0].at)
}

func (o *direct) connect(r *tcp.ForwarderRequest) {
	id := r.ID()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &connection{end: cancel}
	defer func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		delete(o.open, c)
	}()
	var conn net.Conn
	var err error
	to := addrPort(id.LocalAddress, id.LocalPort)
	for i, t := range o.targets(to.Addr()) {
		o.mu.Lock()
		ok := o.goes(t) && (i > 0 || len(o.open) < maxConnections)
		if ok {
			c.target = t
			o.open[c] = struct{}{}
		}
		o.mu.Unlock()
		if !ok {
			break
		}
		// Without keepalives: they are for an app to ask for, and wake the phone.
		conn, err = (&net.Dialer{KeepAlive: -1}).DialContext(ctx, "tcp", netip.AddrPortFrom(t.at, to.Port()).String())
		if err == nil || ctx.Err() != nil {
			break
		}
	}
	if conn == nil {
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
