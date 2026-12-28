//go:build linux && !android

package supervisor

import (
	"log/slog"
	"net"
	"os"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/gate"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	agentworker "github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// arrivals is reality whose worker's listener only tells of each connection.
type arrivals struct {
	*reality.Transport
	transport.Listener
	came chan struct{}
}

func (a arrivals) Name() string { return reality.Name }

func (a arrivals) Handoff(string, []byte, transport.Admission) (transport.HandoffListener, error) {
	return a, nil
}

func (a arrivals) ServeStream(h transport.StreamHandoff) { h.Close(); a.came <- struct{}{} }

func (a arrivals) Close() error { return nil }

// connPair is a socket's ends.
func connPair(t *testing.T) (ours, theirs *ipc.Conn) {
	t.Helper()
	ours, f, err := ipc.NewChild()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ours.Close() })
	theirs, err = ipc.FromFile(f)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = theirs.Close() })
	return ours, theirs
}

func tcpFile(t *testing.T) *os.File {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	f, err := c.(*net.TCPConn).File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// A worker that starts while the gate does is due its sockets twice: as any new worker,
// and as the gate has started. What the gate handed over in between waits in the first
// ones, and has to reach the worker, which knows the listener by then.
func TestWhatTheGateHandsAStartingWorkerIsServed(t *testing.T) {
	control, worked := connPair(t)
	ordering, gateEnd := connPair(t)
	space := netmap.SpaceID{1}
	g := idleGateHost(t)
	g.log = slog.New(slog.DiscardHandler)
	g.setLinks(map[transport.SpaceID]map[string][]transport.PeerLink{transport.SpaceID(space): {reality.Name: {{}}}})
	sn := &session{sup: &Supervisor{gate: g, opts: Options{StopTimeout: 5 * time.Second}}, w: &worker{space: space}, control: control}

	if err := sn.connectGate(); err != nil { // no gate yet
		t.Fatal(err)
	}
	g.setListeners([]Listener{{Transport: udp.Name, Address: "192.0.2.1:443"}, {Transport: reality.Name, Address: "192.0.2.1:443"}})
	g.conn = ordering
	if err := sn.connectGate(); err != nil {
		t.Fatal(err)
	}
	m, err := gateEnd.Receive()
	if err != nil {
		t.Fatal(err)
	}
	toWorker, err := ipc.FromFile(m.Files[1])
	m.CloseFiles()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = toWorker.Close() }()
	const connections = 50 // more than a worker reads before it takes other sockets
	for range connections {
		if err := toWorker.TrySend(ipc.StreamMessage(ipc.Stream{Listener: 2}, tcpFile(t), nil)); err != nil {
			t.Fatal(err)
		}
	}
	if err := sn.connectGate(); err != nil {
		t.Fatal(err)
	}
	if err := control.Send(ipc.Message{Kind: ipc.KindStop}); err != nil {
		t.Fatal(err)
	}

	a := arrivals{Transport: reality.New(reality.Options{}), came: make(chan struct{}, connections)}
	reg, err := transport.NewRegistry(a)
	if err != nil {
		t.Fatal(err)
	}
	own := agentworker.NewOwnGate()
	defer own.Close()
	listening := false
	for {
		m, err := worked.Receive()
		if err != nil {
			t.Fatal(err)
		}
		if m.Kind == ipc.KindStop {
			break
		}
		if m.Kind == ipc.KindGate {
			if err := own.Connect(m); err != nil {
				t.Fatal(err)
			}
			continue
		}
		ls, err := ipc.DecodeListeners(m)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range own.Update(ls) {
			if l.Stream && !listening {
				listening = true
				if _, err := l.Listen(reg, transport.Admission{}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	timeout := time.After(10 * time.Second)
	for i := range connections {
		select {
		case <-a.came:
		case <-timeout:
			t.Fatalf("%d of %d connections reached the worker", i, connections)
		}
	}
}

// The next gate is another one, for which the worker gets other sockets.
func TestAWorkerIsConnectedToEachGateOnce(t *testing.T) {
	g := idleGateHost(t)
	var last *ipc.Conn
	told := 0
	for i := range 3 {
		ordering, gateEnd := connPair(t)
		g.conn = ordering
		for range 2 {
			var err error
			if last, err = g.connect(transport.SpaceID{1}, last, func(ipc.Message) error { told++; return nil }); err != nil {
				t.Fatal(err)
			}
		}
		m, err := gateEnd.Receive()
		if err != nil || m.Kind != gate.WorkerMessage(transport.SpaceID{1}, [2]*os.File{}).Kind || told != i+1 {
			t.Fatalf("gate %d got %v (%v), its worker was told %d times", i+1, m.Kind, err, told)
		}
		m.CloseFiles()
	}
}
