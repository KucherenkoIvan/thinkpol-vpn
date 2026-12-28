//go:build linux && !android

package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/gate"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
)

// gateHost runs the gate and keeps what it is told, for the next one. No send to it
// waits: one with a full socket is stuck, and ends.
type gateHost struct {
	opts Options
	log  *slog.Logger
	// started tells the workers of a new gate.
	started func()
	cancel  context.CancelFunc
	done    chan struct{}

	mu        sync.Mutex // Supervisor.mu may be held around it
	conn      *ipc.Conn  // nil while no gate runs
	proc      *process
	asked     time.Time // the question not answered yet; zero: none
	links     []gate.SpaceLinks
	listeners []*publicListener
	nextID    uint32
	// changed is closed, and replaced, when a listener's stage or a worker's changes.
	changed chan struct{}
}

type stage uint8

const (
	unbound stage = iota // or refused (err), and tried again with each question
	handed               // the gate checks it
	serving
	closing // its address is taken until the gate has closed it
)

type publicListener struct {
	Listener
	id     uint32
	stage  stage
	err    error
	counts gate.Counts
}

// listenWithin has room for the checks of a few listeners' sites (package reality).
const listenWithin = 45 * time.Second

func newGateHost(opts Options, started func()) *gateHost {
	ctx, cancel := context.WithCancel(context.Background())
	g := &gateHost{opts: opts, log: opts.Log.With("program", "gate"), started: started, cancel: cancel, done: make(chan struct{}), changed: make(chan struct{})}
	go g.keep(ctx)
	return g
}

func (g *gateHost) close() {
	g.cancel()
	<-g.done
}

func (g *gateHost) keep(ctx context.Context) {
	defer close(g.done)
	var delay time.Duration
	for {
		began := g.opts.now()
		err := g.run(ctx)
		if ctx.Err() != nil {
			return
		}
		delay = g.opts.Backoff.next(delay, g.opts.now().Sub(began))
		g.log.Warn("the gate ended, starting it again", "err", err, "in", delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// run returns why the gate ended.
func (g *gateHost) run(ctx context.Context) error {
	p, conn, err := g.start()
	if err != nil {
		return err
	}
	defer func() {
		g.mu.Lock()
		g.conn = nil
		g.mu.Unlock()
		p.kill()
		_ = conn.Close()
	}()
	heard := make(chan error, 1)
	go func() { heard <- g.hear(conn) }()
	if err := g.tellAll(p, conn); err != nil {
		return err
	}
	g.log.Info("the gate runs", "pid", p.pid)
	g.started()
	g.open(false)
	tick := time.NewTicker(g.opts.CountersInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-p.gone:
			return p.exit()
		case err := <-heard:
			if !errors.Is(err, io.EOF) {
				return err
			}
			heard = nil // its exit tells why
		case <-tick.C:
			if err := g.ask(); err != nil {
				return err
			}
			g.open(true)
		}
	}
}

func (g *gateHost) start() (*process, *ipc.Conn, error) {
	if err := program.KillUser(GateUID); err != nil {
		return nil, nil, err
	}
	conn, child, err := ipc.NewChild()
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = child.Close() }()
	cmd := exec.Command(selfExe, "gate")
	cmd.Args[0] = "thinkpol"
	cmd.Env, cmd.Dir = []string{}, "/"
	out := &program.Output{Log: g.log}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.ExtraFiles = []*os.File{child} // ControlFD
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = program.ProcAttr(GateUID)
	p, err := start(cmd)
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("start: %w", err)
	}
	return p, conn, nil
}

// tellAll makes a new gate the one that is told.
func (g *gateHost) tellAll(p *process, conn *ipc.Conn) error {
	m, err := gate.StartMessage(g.opts.TransportOptions)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.conn, g.proc, g.asked = conn, p, time.Time{}
	g.listeners = slices.DeleteFunc(g.listeners, func(l *publicListener) bool { return l.stage == closing })
	for _, l := range g.listeners {
		l.stage, l.err, l.counts = unbound, nil, gate.Counts{}
	}
	g.send(m)
	return g.sendLinks()
}

// send: g.mu held.
func (g *gateHost) send(m ipc.Message) {
	if g.conn == nil {
		return
	}
	if err := g.conn.TrySend(m); err != nil {
		g.log.Warn("the gate can't be told", "err", err)
		_ = g.proc.cmd.Process.Kill() // run sees it end
	}
}

// sendLinks: g.mu held.
func (g *gateHost) sendLinks() error {
	if g.conn == nil {
		return nil
	}
	m, err := gate.LinksMessage(g.links)
	if err != nil {
		return err
	}
	defer m.CloseFiles()
	g.send(m)
	return nil
}

// ask fails if the gate left the last question unanswered.
func (g *gateHost) ask() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.opts.now()
	if !g.asked.IsZero() {
		if now.Sub(g.asked) > g.opts.StopTimeout {
			return fmt.Errorf("it doesn't answer: %w", os.ErrDeadlineExceeded)
		}
		return nil
	}
	g.asked = now
	g.send(ipc.Message{Kind: ipc.KindCounters})
	return nil
}

// hear takes what the gate says as a stranger's: it may be taken over.
func (g *gateHost) hear(conn *ipc.Conn) error {
	for {
		m, err := conn.Receive()
		if err != nil {
			return err
		}
		m.CloseFiles()
		switch m.Kind {
		case ipc.KindCounters:
			var counts []gate.Counts
			if err := json.Unmarshal(m.Payload, &counts); err != nil {
				return fmt.Errorf("its counters: %w", err)
			}
			g.mu.Lock()
			g.asked = time.Time{}
			for _, c := range counts {
				if l := g.listener(c.ID); l != nil {
					l.counts = c
				}
			}
			g.mu.Unlock()
		case ipc.KindListen:
			var h gate.Heard
			if err := json.Unmarshal(m.Payload, &h); err != nil {
				return fmt.Errorf("a listener's answer: %w", err)
			}
			g.heard(h)
		default:
			return fmt.Errorf("unexpected %v message", m.Kind)
		}
	}
}

func (g *gateHost) heard(h gate.Heard) {
	g.mu.Lock()
	l := g.listener(h.ID)
	switch {
	case l == nil:
	case l.stage == closing && h.Closed:
		g.listeners = slices.DeleteFunc(g.listeners, func(x *publicListener) bool { return x == l })
	case l.stage == handed && h.Err != "":
		l.stage, l.err = unbound, errors.New(h.Err[:min(len(h.Err), 512)])
	case l.stage == handed:
		l.stage = serving
	}
	g.wakeLocked()
	g.mu.Unlock()
	if h.Closed {
		g.open(false) // what waited for its address
	}
}

// listener: g.mu held.
func (g *gateHost) listener(id uint32) *publicListener {
	if i := slices.IndexFunc(g.listeners, func(l *publicListener) bool { return l.id == id }); i >= 0 {
		return g.listeners[i]
	}
	return nil
}

// changes must be taken before a check, so no change is missed. wake makes one.
func (g *gateHost) changes() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.changed
}

func (g *gateHost) wake() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.wakeLocked()
}

func (g *gateHost) wakeLocked() {
	close(g.changed)
	g.changed = make(chan struct{})
}

func (g *gateHost) setLinks(inbound map[transport.SpaceID]map[string][]transport.PeerLink) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.links = g.links[:0]
	for space, links := range inbound {
		g.links = append(g.links, gate.SpaceLinks{Space: space, Links: links})
	}
	if err := g.sendLinks(); err != nil {
		g.log.Error("telling the gate the links", "err", err)
		_ = g.proc.cmd.Process.Kill() // it must not go on with the last ones
	}
}

// want makes the listeners those of ls, without opening the new ones. One whose
// settings changed is another listener.
func (g *gateHost) want(ls []Listener) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, l := range slices.Clone(g.listeners) {
		if l.stage == closing || slices.ContainsFunc(ls, l.same) {
			continue
		}
		if l.stage == unbound || g.conn == nil {
			g.listeners = slices.DeleteFunc(g.listeners, func(x *publicListener) bool { return x == l })
			continue
		}
		l.stage = closing
		if m, err := gate.CloseMessage(l.id); err == nil {
			g.send(m)
		}
	}
	for _, l := range ls {
		if !slices.ContainsFunc(g.listeners, func(x *publicListener) bool { return x.stage != closing && x.same(l) }) {
			g.nextID++
			g.listeners = append(g.listeners, &publicListener{Listener: l, id: g.nextID})
		}
	}
}

func (l *publicListener) same(o Listener) bool {
	return l.Transport == o.Transport && l.Address == o.Address && string(l.Settings) == string(o.Settings)
}

// open binds what isn't bound and hands it to the gate. again takes those refused too.
func (g *gateHost) open(again bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conn == nil {
		return
	}
	for _, l := range g.listeners {
		taken := slices.ContainsFunc(g.listeners, func(x *publicListener) bool {
			return x.stage == closing && x.Address == l.Address && x.Transport == l.Transport
		})
		if l.stage != unbound || taken || l.err != nil && !again {
			continue
		}
		if l.err = g.hand(l); l.err == nil {
			l.stage = handed
		}
		g.wakeLocked()
	}
}

// hand: g.mu held.
func (g *gateHost) hand(l *publicListener) error {
	socket, err := bind(g.opts.Transports, l.Listener)
	if err != nil {
		return err
	}
	defer func() { _ = socket.Close() }()
	m, err := gate.ListenMessage(gate.Listener{ID: l.id, Transport: l.Transport, Settings: l.Settings}, socket)
	if err != nil {
		return err
	}
	g.send(m)
	return nil
}

// awaitOpened returns why the gate refused listeners, once it has answered for each.
func (g *gateHost) awaitOpened() error {
	timeout := time.NewTimer(listenWithin)
	defer timeout.Stop()
	for {
		changed := g.changes()
		waits, err := g.refused()
		if !waits {
			return err
		}
		select {
		case <-changed:
		case <-g.done:
			return errors.New("supervisor: closed")
		case <-timeout.C:
			return errors.Join(err, fmt.Errorf("supervisor: the gate hasn't opened every listener in %v", listenWithin))
		}
	}
}

func (g *gateHost) refused() (waits bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, l := range g.listeners {
		switch {
		case l.err != nil:
			err = errors.Join(err, fmt.Errorf("supervisor: listener %s %s: %w", l.Transport, l.Address, l.err))
		case l.stage == unbound, l.stage == handed:
			waits = true
		}
	}
	return waits, err
}

func (g *gateHost) infos() []ListenerInfo {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []ListenerInfo
	for _, l := range g.listeners {
		if l.stage == serving {
			out = append(out, ListenerInfo{Transport: l.Transport, Address: l.Address, Counts: l.counts})
		}
	}
	return out
}

// workerListeners leaves out the stream listeners of transports the space has no
// inbound links of: their settings hold reality's private key, which a space that
// can't be routed their connections must never get.
func (g *gateHost) workerListeners(space transport.SpaceID) []ipc.Listener {
	g.mu.Lock()
	defer g.mu.Unlock()
	var links map[string][]transport.PeerLink
	for _, sp := range g.links {
		if sp.Space == space {
			links = sp.Links
		}
	}
	var out []ipc.Listener
	for _, l := range g.listeners {
		if l.stage == closing {
			continue
		}
		il := ipc.Listener{ID: l.id, Transport: l.Transport, Address: l.Address}
		if t, _ := g.opts.Transports.Get(l.Transport); isStream(t) {
			if len(links[l.Transport]) == 0 {
				continue
			}
			il.Stream, il.Settings = true, l.Settings
		}
		out = append(out, il)
	}
	return out
}

func isStream(t transport.Transport) bool {
	_, is := t.(transport.StreamRoutable)
	return is
}

// connect makes the sockets between the gate and space's worker and returns the
// worker's ends, the caller's to close; none while no gate runs.
func (g *gateHost) connect(space transport.SpaceID) ([]*os.File, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conn == nil {
		return nil, nil
	}
	data, err := ipc.NewPair()
	if err != nil {
		return nil, err
	}
	control, err := ipc.NewPair()
	if err != nil {
		ipc.Message{Files: data[:]}.CloseFiles()
		return nil, err
	}
	m := gate.WorkerMessage(space, [2]*os.File{data[0], control[0]})
	defer m.CloseFiles()
	g.send(m)
	return []*os.File{data[1], control[1]}, nil
}

// bind opens l's socket as the gate's user, so that what it sends is the gate's to the
// firewall, and doesn't listen on it.
func bind(reg *transport.Registry, l Listener) (socket *os.File, err error) {
	t, _ := reg.Get(l.Transport)
	err = program.As(GateUID, GateUID, func() error {
		pt, packets := t.(transport.PacketRoutable)
		if !packets {
			socket, err = bindTCP(l.Address)
			return err
		}
		pc, err := pt.ListenPacket(context.Background(), transport.ListenConfig{Address: l.Address, Settings: l.Settings})
		if err != nil {
			return err
		}
		defer func() { _ = pc.Close() }()
		transport.GrowReceiveBuffer(pc)
		socket, err = pc.File()
		return err
	})
	return socket, err
}

// bindTCP is what net.Listen does before listen, for one address family.
func bindTCP(address string) (*os.File, error) {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, fmt.Errorf("listen address: %w", err)
	}
	family, to := unix.AF_INET6, unix.Sockaddr(&unix.SockaddrInet6{Port: int(ap.Port()), Addr: ap.Addr().As16()})
	if a := ap.Addr().Unmap(); a.Is4() {
		family, to = unix.AF_INET, &unix.SockaddrInet4{Port: int(ap.Port()), Addr: a.As4()}
	}
	fd, err := unix.Socket(family, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.IPPROTO_TCP)
	if err != nil {
		return nil, os.NewSyscallError("socket", err)
	}
	f := os.NewFile(uintptr(fd), address)
	err = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1)
	if err == nil && family == unix.AF_INET6 {
		err = unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_V6ONLY, 1)
	}
	if err == nil {
		err = unix.Bind(fd, to)
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("listen on %s: %w", address, os.NewSyscallError("bind", err))
	}
	return f, nil
}

// checkListeners returns the listeners that can be, what the gate has to reach for them,
// and why the others can't.
func (s *Supervisor) checkListeners(ls []Listener) (good []Listener, reach gateReach, refused error) {
	for _, l := range ls {
		if err := s.checkListener(l, &reach); err != nil {
			refused = errors.Join(refused, fmt.Errorf("supervisor: listener %s %s: %w", l.Transport, l.Address, err))
			continue
		}
		good = append(good, l)
	}
	return good, reach, refused
}

func (s *Supervisor) checkListener(l Listener, reach *gateReach) error {
	ap, err := netip.ParseAddrPort(l.Address)
	if err != nil {
		return err
	}
	if ap.Port() >= MasqueradePorts[0] && ap.Port() <= MasqueradePorts[1] {
		return fmt.Errorf("port inside the masquerade range %d-%d", MasqueradePorts[0], MasqueradePorts[1])
	}
	t, _ := s.opts.Transports.Get(l.Transport)
	switch t := t.(type) {
	case transport.PacketRoutable:
		reach.ports = append(reach.ports, ap.Port())
	case transport.StreamRoutable:
		site, err := t.Target(l.Settings)
		if err != nil {
			return err
		}
		reach.sites = append(reach.sites, site)
	default:
		return errors.New("no transport for a shared listener")
	}
	return nil
}

// openTo lets the gate's user reach that and no more.
func (s *Supervisor) openTo(reach gateReach) error {
	s.setMu.Lock()
	defer s.setMu.Unlock()
	s.mu.Lock()
	was, before, closed := s.gateReach, s.spaceEgresses(), s.closed
	s.gateReach = reach
	s.mu.Unlock()
	if closed {
		return errors.New("supervisor: closed")
	}
	if was.equal(reach) {
		return nil
	}
	err := s.applyTables(before)
	if err != nil {
		s.mu.Lock()
		s.gateReach = was
		s.mu.Unlock()
	}
	return err
}

// awaitWorkers waits a little for every worker to run: a member's first connection to a
// listener that serves before them would be closed.
func (s *Supervisor) awaitWorkers() {
	timeout := time.NewTimer(s.opts.StopTimeout)
	defer timeout.Stop()
	for {
		changed := s.gate.changes()
		s.mu.Lock()
		workers := slices.Collect(maps.Values(s.workers))
		s.mu.Unlock()
		if !slices.ContainsFunc(workers, func(w *worker) bool { return !w.info().Ready }) {
			return
		}
		select {
		case <-changed:
		case <-timeout.C:
			return
		}
	}
}
