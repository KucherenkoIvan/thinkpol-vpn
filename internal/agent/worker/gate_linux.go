//go:build linux && !android

package worker

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// gateLink is the worker's sockets to the gate, which gets new ones when it starts
// again. The gate reads what strangers send, so nothing it says ends the worker.
type gateLink struct {
	data    atomic.Pointer[ipc.Conn] // nil before the first
	control *ipc.Conn
	readers sync.WaitGroup
}

// SendDatagrams loses them, as a network would, while the gate is down.
func (g *gateLink) SendDatagrams(m *ipc.Datagrams) error {
	if data := g.data.Load(); data != nil {
		_ = data.SendDatagrams(m)
	}
	return nil
}

func (g *gateLink) close() {
	if data := g.data.Load(); data != nil {
		_ = data.Close()
		_ = g.control.Close()
	}
	g.readers.Wait()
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
	g.readers.Go(func() {
		data.Each(func(m ipc.Message) {
			m.CloseFiles()
			_ = shared.datagrams(m.Payload)
		})
	})
	g.readers.Go(func() {
		control.Each(func(m ipc.Message) { fromGate(m, shared, counters) })
	})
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
	if _, ok := conn.(*net.TCPConn); !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("worker: a %T from the gate", conn)
	}
	return conn, nil
}
