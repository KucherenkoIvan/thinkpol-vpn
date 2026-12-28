//go:build linux && !android

package gate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
)

// Run is the gate's process. It ends with the supervisor.
func Run(log *slog.Logger, transports func(options map[string]json.RawMessage) (*transport.Registry, error)) error {
	control, err := ipc.FromFD(ipc.ControlFD, "control")
	if err != nil {
		return fmt.Errorf("gate: %w", err)
	}
	defer func() { _ = control.Close() }()
	if err := confine(); err != nil {
		return fmt.Errorf("gate: %w", err)
	}
	m, err := control.Receive()
	if err != nil {
		return fmt.Errorf("gate: waiting for its start: %w", err)
	}
	var start Start
	if err := json.Unmarshal(m.Payload, &start); err != nil || m.Kind != ipc.KindInit || start.Version != ipc.Version {
		return fmt.Errorf("gate: %v of version %d, want %v of %d: %w", m.Kind, start.Version, ipc.KindInit, ipc.Version, err)
	}
	reg, err := transports(start.Transports)
	if err != nil {
		return fmt.Errorf("gate: %w", err)
	}
	g := &gate{shared: newShared(reg, log, time.Now), says: json.NewEncoder(os.NewFile(SaysFD, "says")), workers: map[transport.SpaceID]*workerEnds{}}
	for {
		m, err := control.Receive()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err == nil {
			err = g.obey(m)
		}
		if err != nil {
			return fmt.Errorf("gate: %w", err)
		}
	}
}

// confine checks that the supervisor started the process with nothing, and closes the
// ways to more.
func confine() error {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if err := unix.Capget(&hdr, &caps[0]); err != nil {
		return fmt.Errorf("capget: %w", err)
	}
	if held := caps[0].Permitted | caps[1].Permitted; held != 0 || os.Getuid() == 0 {
		return errors.New("it has rights on the machine")
	}
	// The flag is a thread's, and Go runs goroutines across threads.
	if _, _, e := syscall.AllThreadsSyscall(unix.SYS_PRCTL, unix.PR_SET_NO_NEW_PRIVS, 1, 0); e != 0 {
		return fmt.Errorf("no_new_privs: %w", e)
	}
	return program.Bound()
}

// LinksMessage is of every space served. The caller closes its file.
func LinksMessage(spaces []SpaceLinks) (ipc.Message, error) {
	b, err := json.Marshal(spaces)
	if err != nil {
		return ipc.Message{}, fmt.Errorf("gate: encode links: %w", err)
	}
	f, err := ipc.SealedFile("thinkpol-links", b)
	if err != nil {
		return ipc.Message{}, fmt.Errorf("gate: links: %w", err)
	}
	return ipc.Message{Kind: ipc.KindLinks, Files: []*os.File{f}}, nil
}

type gate struct {
	*shared
	mu      sync.Mutex // guards says
	says    *json.Encoder
	workers map[transport.SpaceID]*workerEnds
}

// workerEnds are the gate's ends of the sockets to one worker.
type workerEnds struct{ data, control *ipc.Conn }

func (we *workerEnds) close() { _ = we.data.Close(); _ = we.control.Close() }

// obey takes an order of the supervisor's, which waits for nothing.
func (g *gate) obey(m ipc.Message) error {
	switch m.Kind {
	case ipc.KindLinks:
		b, err := m.ReadFile()
		if err != nil {
			return err
		}
		var spaces []SpaceLinks
		if err := json.Unmarshal(b, &spaces); err != nil {
			return fmt.Errorf("links: %w", err)
		}
		inbound := map[transport.SpaceID]map[string][]transport.PeerLink{}
		for _, sp := range spaces {
			inbound[sp.Space] = sp.Links
		}
		g.setSpaces(inbound)
		return nil
	case ipc.KindGate:
		defer m.CloseFiles()
		return g.connect(m)
	case ipc.KindListen:
		return g.listen(m)
	case ipc.KindCounters:
		return g.report()
	}
	m.CloseFiles()
	return fmt.Errorf("unexpected %v message", m.Kind)
}

func (g *gate) connect(m ipc.Message) error {
	if len(m.Payload) != len(transport.SpaceID{}) || len(m.Files) != 2 {
		return errors.New("malformed worker message")
	}
	space := transport.SpaceID(m.Payload)
	g.log.Warn("diag: a worker's sockets", "at", time.Now())
	data, err := ipc.FromFile(m.Files[0])
	if err != nil {
		return err
	}
	control, err := ipc.FromFile(m.Files[1])
	if err != nil {
		return err
	}
	if old := g.workers[space]; old != nil {
		old.close()
	}
	we := &workerEnds{data: data, control: control}
	g.workers[space] = we
	detach := g.attach(space, &workerSockets{data: data, control: control})
	g.log.Warn("diag: attached", "at", time.Now())
	go func() {
		defer func() { g.log.Warn("diag: the worker's end closed", "at", time.Now()) }()
		defer we.close()
		defer detach()
		data.Each(func(m ipc.Message) {
			m.CloseFiles()
			_ = ipc.EachRun(m.Payload, func(h ipc.DatagramHeader, ds [][]byte) { g.reply(space, h, ds) })
		})
	}()
	return nil
}

func (g *gate) listen(m ipc.Message) error {
	var l Listener
	if err := json.Unmarshal(m.Payload, &l); err != nil || len(m.Files) != 1 {
		return fmt.Errorf("listener with %d sockets: %w", len(m.Files), err)
	}
	go func() {
		defer m.CloseFiles()
		g.keepTrying(l, socketOf(m.Files[0]), func(h Heard) error { return g.say(Said{Heard: &h}) })
	}()
	return nil
}

func (g *gate) say(s Said) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.says.Encode(s)
}

// socketOf's sockets have descriptors of their own.
func socketOf(f *os.File) Socket {
	if pc, err := net.FilePacketConn(f); err == nil {
		uc, _ := pc.(*net.UDPConn)
		return Socket{Packets: uc}
	}
	return Socket{Listen: func() (net.Listener, error) {
		if err := unix.Listen(int(f.Fd()), math.MaxInt32); err != nil { // the kernel lowers it to its limit
			return nil, os.NewSyscallError("listen", err)
		}
		return net.FileListener(f)
	}}
}

// report answers how the gate does: that it answers at all says that it lives. The
// workers get their spaces' own figures.
func (g *gate) report() error {
	g.dropExpired()
	for space, we := range g.workers {
		if m, err := ipc.CountersMessage(g.counters(space)); err == nil {
			_ = we.control.TrySend(m) // skipped when the socket is full, or the worker gone
		}
	}
	return g.say(Said{Counts: g.counts()})
}
