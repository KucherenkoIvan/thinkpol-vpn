package localapi

import (
	"net"
	"sync"
)

// MaxConns is more than the CLI and a tray app need; a client over it only waits.
const MaxConns = 32

// limitListener holds at most MaxConns connections open: Accept waits for one to
// close.
type limitListener struct {
	net.Listener
	slots  chan struct{}
	done   chan struct{}
	once   sync.Once
	closed func()
}

// newLimitListener calls closed once l is closed.
func newLimitListener(l net.Listener, closed func()) *limitListener {
	return &limitListener{Listener: l, slots: make(chan struct{}, MaxConns), done: make(chan struct{}), closed: closed}
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitedConn{Conn: c, release: func() { <-l.slots }}, nil
}

func (l *limitListener) Close() error {
	err := l.Listener.Close()
	l.once.Do(func() {
		close(l.done)
		l.closed()
	})
	return err
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
