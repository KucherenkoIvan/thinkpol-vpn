//go:build linux && !android

package worker

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sync/atomic"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// gateLink is the worker's sockets to the gate, which gets new ones when it starts
// again. The gate reads what strangers send, so nothing it says ends the worker, and
// nothing waits for what closes a descriptor it sent (ipc.Conn.SendOnly).
type gateLink struct {
	data    atomic.Pointer[ipc.Conn] // nil before the first
	control *ipc.Conn
	// lossy: what a gate that is behind has no room for is lost too.
	lossy bool
}

// SendDatagrams loses them, as a network would, while the gate is down.
func (g *gateLink) SendDatagrams(m *ipc.Datagrams) error {
	switch data := g.data.Load(); {
	case data == nil:
	case g.lossy:
		_ = data.TrySendDatagrams(m)
	default:
		_ = data.SendDatagrams(m)
	}
	return nil
}

// OwnGate is a device's end of its gate, in the process that has the links. Nothing there
// ever waits for the gate: the member's own traffic goes the same way.
type OwnGate struct {
	link   *gateLink
	shared *sharedListeners
	// counters are nobody's here.
	counters chan ipc.SharedCounters
}

func NewOwnGate() *OwnGate {
	link := &gateLink{lossy: true}
	return &OwnGate{link: link, shared: newSharedListeners(link), counters: make(chan ipc.SharedCounters, 1)}
}

// Connect takes the ends of the sockets to a new gate.
func (o *OwnGate) Connect(m ipc.Message) error { return o.link.connect(m, o.shared, o.counters) }

func (o *OwnGate) Update(ls []ipc.Listener) []SharedListener { return o.shared.update(ls) }

// Close comes after the gate's end.
func (o *OwnGate) Close() {
	o.shared.update(nil)
	o.link.close()
}

func (g *gateLink) close() {
	if data := g.data.Load(); data != nil {
		for _, c := range []*ipc.Conn{data, g.control} {
			go func() { _ = c.Close() }()
		}
	}
}

// connect takes the sockets in m in place of the last ones.
func (g *gateLink) connect(m ipc.Message, shared *sharedListeners, counters chan ipc.SharedCounters) error {
	defer m.CloseFiles()
	if len(m.Files) != 2 {
		return fmt.Errorf("worker: %d sockets to the gate", len(m.Files))
	}
	data, err := ipc.FromFile(m.Files[0])
	if err != nil {
		return fmt.Errorf("worker: %w", err)
	}
	control, err := ipc.FromFile(m.Files[1])
	if err != nil {
		_ = data.Close()
		return fmt.Errorf("worker: %w", err)
	}
	g.close()
	g.control = control
	g.data.Store(data)
	go data.Each(func(m ipc.Message) {
		m.CloseFiles()
		_ = shared.datagrams(m.Payload)
	})
	go control.Each(func(m ipc.Message) { fromGate(m, shared, counters) })
	return nil
}

func fromGate(m ipc.Message, shared *sharedListeners, counters chan ipc.SharedCounters) {
	if m.Kind == ipc.KindStream {
		st, f, tf, err := ipc.DecodeStream(m)
		if err != nil {
			return
		}
		if h, err := streamHandoff(st, f, tf); err == nil { // else that connection is lost
			shared.stream(st.Listener, h)
		}
		return
	}
	m.CloseFiles()
	if c, err := ipc.DecodeCounters(m); err == nil {
		latest(counters, c)
	}
}

// streamHandoff closes the files either way.
func streamHandoff(st ipc.Stream, f, tf *os.File) (transport.StreamHandoff, error) {
	h := transport.StreamHandoff{Consumed: st.Consumed, TargetRead: st.TargetRead, Learned: st.Learned}
	var err, terr error
	h.Conn, err = tcpConn(f)
	if tf != nil {
		h.Target, terr = tcpConn(tf)
	}
	if err := errors.Join(err, terr); err != nil {
		h.Close()
		return transport.StreamHandoff{}, err
	}
	return h, nil
}

// tcpConn closes f. A nil net.Conn comes with an error.
func tcpConn(f *os.File) (net.Conn, error) {
	conn, err := net.FileConn(f)
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	tc, ok := conn.(*net.TCPConn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("worker: a %T from the gate", conn)
	}
	// Without it the next gate's listener couldn't have the port while the connection lives.
	control(tc, func(fd int) { _ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1) })
	return handedConn{tc}, nil
}

// handedConn is a connection that the gate can still change while it has a copy.
type handedConn struct{ *net.TCPConn }

func (c handedConn) Close() error {
	go func() {
		control(c.TCPConn, func(fd int) {
			if l, err := unix.GetsockoptLinger(fd, unix.SOL_SOCKET, unix.SO_LINGER); err == nil && l.Linger != 0 { // 0 is ours: a reset
				_ = unix.SetsockoptLinger(fd, unix.SOL_SOCKET, unix.SO_LINGER, &unix.Linger{})
			}
		})
		_ = c.TCPConn.Close()
	}()
	return nil
}

func control(c *net.TCPConn, f func(fd int)) {
	if raw, err := c.SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) { f(int(fd)) })
	}
}
