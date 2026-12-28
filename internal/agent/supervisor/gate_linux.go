//go:build linux && !android

package supervisor

import (
	"bufio"
	"cmp"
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
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
)

// gateChain confines the gate's user to what its listeners need.
const gateChain = "gate"

// gateHost runs the gate and keeps what it is told, for the next one. The listeners never
// change under a gate: others get a new one. No send to it waits: one with a full socket
// is stuck, and ends.
type gateHost struct {
	opts Options
	// confine is a device's, nil on a server ([GateOptions]).
	confine func(*firewall.Reach) error
	log     *slog.Logger
	// started tells the workers of a new gate, which ends if that fails.
	started func() error
	cancel  context.CancelFunc
	done    chan struct{}

	mu        sync.Mutex // Supervisor.mu may be held around it
	conn      *ipc.Conn  // nil while no gate runs
	proc      *process
	asked     time.Time // the question not answered yet; zero: none
	links     []gate.SpaceLinks
	listeners []*publicListener
	nextID    uint32
	// stale: the gate that runs, or none, was started with other listeners. relisted
	// has a token then.
	stale    bool
	relisted chan struct{}
	// heard has a token when a listener's state changed.
	heard chan struct{}
}

// publicListener is one, and what the last gate said of it.
type publicListener struct {
	Listener
	id      uint32
	unbound bool // the last gate didn't get its socket
	serving bool
	err     error // why not; nil too before the gate says
	counts  gate.Counts
}

var errRelisted = errors.New("its listeners changed")

// listenWithin has room for the checks of a few listeners' sites (package reality).
const listenWithin = 45 * time.Second

func newGateHost(opts Options, confine func(*firewall.Reach) error, started func() error) *gateHost {
	ctx, cancel := context.WithCancel(context.Background())
	g := &gateHost{
		opts: opts, confine: confine, log: opts.Log.With("program", "gate"), started: started, cancel: cancel,
		done: make(chan struct{}), relisted: make(chan struct{}, 1), heard: make(chan struct{}, 1),
	}
	go g.keep(ctx)
	return g
}

func (g *gateHost) close() {
	g.cancel()
	<-g.done
}

// keep has a gate run while there are listeners.
func (g *gateHost) keep(ctx context.Context) {
	defer close(g.done)
	defer g.letGo()
	var delay time.Duration
	for ctx.Err() == nil {
		var wait <-chan time.Time
		if g.renew() {
			began := g.opts.now()
			err := g.run(ctx)
			if ctx.Err() != nil || errors.Is(err, errRelisted) {
				continue
			}
			delay = g.opts.Backoff.next(delay, g.opts.now().Sub(began))
			g.log.Warn("the gate ended, starting it again", "err", err, "in", delay)
			wait = time.After(delay)
		} else {
			g.letGo()
		}
		select {
		case <-ctx.Done():
		case <-g.relisted:
		case <-wait:
		}
	}
}

// confineUser comes before a device's gate starts, and again while it runs: whoever loads
// other rules into the machine's firewall may flush these.
func (g *gateHost) confineUser() error {
	if g.confine == nil {
		return nil
	}
	g.mu.Lock()
	var reach firewall.Reach
	for _, l := range g.listeners {
		if !l.unbound { // else its port is another program's
			_ = addReach(&reach, g.opts.Transports, l.Listener) // checked when it was taken
		}
	}
	g.mu.Unlock()
	return g.confine(&reach)
}

// letGo comes once no gate runs.
func (g *gateHost) letGo() {
	if g.confine == nil {
		return
	}
	if err := g.confine(nil); err != nil {
		g.log.Warn("the gate's rules stay in the firewall", "err", err)
	}
}

// renew forgets what the last gate said, once it is gone. It reports whether there is
// anything for a next one to do.
func (g *gateHost) renew() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-g.relisted: // the next one gets that list
	default:
	}
	g.stale, g.asked = false, time.Time{}
	for _, l := range g.listeners {
		l.unbound, l.serving, l.err, l.counts = false, false, nil, gate.Counts{}
	}
	signal(g.heard)
	return len(g.listeners) > 0
}

// run returns why the gate ended.
func (g *gateHost) run(ctx context.Context) error {
	if err := g.confineUser(); err != nil {
		return err
	}
	p, conn, says, err := g.start()
	if err != nil {
		return err
	}
	heard := make(chan error, 1)
	var hearing sync.WaitGroup
	hearing.Go(func() { heard <- g.hear(says) })
	defer func() {
		g.mu.Lock()
		g.conn = nil
		g.mu.Unlock()
		p.kill()
		_ = conn.Close()
		_ = says.Close()
		hearing.Wait()
	}()
	unbound, err := g.tellAll(p, conn)
	if err == nil && len(unbound) > 0 {
		err = g.confineUser()
	}
	if err != nil {
		return err
	}
	g.log.Info("the gate runs", "pid", p.pid)
	if err := g.started(); err != nil {
		return err
	}
	tick := time.NewTicker(g.opts.CountersInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-g.relisted:
			return errRelisted
		case <-p.gone:
			return p.exit()
		case err := <-heard:
			if !errors.Is(err, io.EOF) {
				return err
			}
			heard = nil // its exit tells why
		case <-tick.C:
			if err := cmp.Or(g.ask(), g.confineUser()); err != nil {
				return err
			}
			if slices.ContainsFunc(unbound, g.canBind) {
				return errRelisted
			}
		}
	}
}

// start returns too the pipe that the gate writes on: its socket sends us nothing, so no
// descriptor of its choice is ever ours.
func (g *gateHost) start() (p *process, conn *ipc.Conn, says *os.File, err error) {
	if err := program.KillUser(GateUID); err != nil {
		return nil, nil, nil, err
	}
	conn, child, err := ipc.NewChild()
	if err != nil {
		return nil, nil, nil, err
	}
	defer func() { _ = child.Close() }()
	says, theirs, err := os.Pipe()
	if err != nil {
		_ = conn.Close()
		return nil, nil, nil, err
	}
	defer func() { _ = theirs.Close() }()
	cmd := exec.Command(selfExe, "gate")
	cmd.Args[0] = "thinkpol"
	cmd.Env, cmd.Dir = []string{}, "/"
	out := &program.Output{Log: g.log}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.ExtraFiles = []*os.File{child, theirs} // ControlFD, SaysFD
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = program.ProcAttr(GateUID)
	if err = conn.SendOnly(); err == nil {
		p, err = start(cmd)
	}
	if err != nil {
		_ = conn.Close()
		_ = says.Close()
		return nil, nil, nil, fmt.Errorf("start: %w", err)
	}
	return p, conn, says, nil
}

// tellAll makes a new gate the one that is told, and returns the listeners whose
// addresses can't be bound.
func (g *gateHost) tellAll(p *process, conn *ipc.Conn) (unbound []Listener, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	options := map[string]json.RawMessage{} // no other transport's: a plugin's may hold a secret
	for _, l := range g.listeners {
		if o := g.opts.TransportOptions[l.Transport]; o != nil {
			options[l.Transport] = o
		}
	}
	m, err := gate.StartMessage(options)
	if err != nil {
		return nil, err
	}
	g.conn, g.proc = conn, p
	g.send(m)
	if err := g.sendLinks(); err != nil {
		return nil, err
	}
	for _, l := range g.listeners {
		if l.err = g.hand(l); l.err != nil {
			l.unbound = true
			unbound = append(unbound, l.Listener)
		}
	}
	signal(g.heard)
	return unbound, nil
}

func (g *gateHost) canBind(l Listener) bool {
	socket, err := g.bind(l)
	if err != nil {
		return false
	}
	_ = socket.Close()
	return true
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
	m, err := gate.LinksMessage(g.linksToListeners())
	if err != nil {
		return err
	}
	defer m.CloseFiles()
	g.send(m)
	return nil
}

// linksToListeners leaves out the links of transports without a listener: their secrets
// are nothing to the gate. g.mu held.
func (g *gateHost) linksToListeners() []gate.SpaceLinks {
	out := slices.Clone(g.links)
	for i := range out {
		out[i].Links = maps.Clone(out[i].Links)
		maps.DeleteFunc(out[i].Links, func(name string, _ []transport.PeerLink) bool {
			return !slices.ContainsFunc(g.listeners, func(l *publicListener) bool { return l.Transport == name })
		})
	}
	return out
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
func (g *gateHost) hear(says io.Reader) error {
	lines := bufio.NewScanner(says)
	lines.Buffer(nil, ipc.MaxMessageSize)
	for lines.Scan() {
		var s gate.Said
		if err := json.Unmarshal(lines.Bytes(), &s); err != nil {
			return fmt.Errorf("what it says: %w", err)
		}
		g.take(s)
	}
	return cmp.Or(lines.Err(), io.EOF)
}

func (g *gateHost) take(s gate.Said) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s.Heard == nil {
		g.asked = time.Time{}
		for _, c := range s.Counts {
			if l := g.listener(c.ID); l != nil {
				l.counts = c
			}
		}
		return
	}
	if l := g.listener(s.Heard.ID); l != nil {
		l.serving, l.err = s.Heard.Err == "", nil
		if !l.serving {
			l.err = errors.New(s.Heard.Err[:min(len(s.Heard.Err), 512)])
		}
	}
	signal(g.heard)
}

// listener: g.mu held.
func (g *gateHost) listener(id uint32) *publicListener {
	if i := slices.IndexFunc(g.listeners, func(l *publicListener) bool { return l.id == id }); i >= 0 {
		return g.listeners[i]
	}
	return nil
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

// setListeners has a new gate started if ls differ from what the last was started with.
// A listener keeps its id, and with it the connections a worker has from it.
func (g *gateHost) setListeners(ls []Listener) {
	g.mu.Lock()
	defer g.mu.Unlock()
	next := make([]*publicListener, 0, len(ls))
	changed := len(ls) != len(g.listeners)
	for _, l := range ls {
		if i := slices.IndexFunc(g.listeners, func(x *publicListener) bool { return x.same(l) }); i >= 0 {
			next = append(next, g.listeners[i])
			continue
		}
		changed = true
		g.nextID++
		next = append(next, &publicListener{Listener: l, id: g.nextID})
	}
	if !changed {
		return
	}
	g.listeners, g.stale = next, true
	signal(g.relisted)
}

func (l *publicListener) same(o Listener) bool {
	return l.Transport == o.Transport && l.Address == o.Address && l.Interface == o.Interface && string(l.Settings) == string(o.Settings)
}

// hand: g.mu held.
func (g *gateHost) hand(l *publicListener) error {
	socket, err := g.bind(l.Listener)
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

// awaitAnswers returns why listeners don't serve, once a gate has answered for each. It
// has one caller at a time.
func (g *gateHost) awaitAnswers() error {
	timeout := time.NewTimer(listenWithin)
	defer timeout.Stop()
	for {
		waits, err := g.refused()
		if !waits {
			return err
		}
		select {
		case <-g.heard:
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
	waits = g.stale
	for _, l := range g.listeners {
		if l.err != nil {
			err = errors.Join(err, fmt.Errorf("supervisor: listener %s %s: %w", l.Transport, l.Address, l.err))
		}
		waits = waits || l.err == nil && !l.serving
	}
	return waits, err
}

func (g *gateHost) infos() []ListenerInfo {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []ListenerInfo
	for _, l := range g.listeners {
		if l.serving && !g.stale {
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

// connect joins the gate that runs with who serves space, whom tell gives its ends of the
// sockets, and returns that gate, for the next call. Nothing is done if it is last, whose
// sockets may hold connections already, or if none runs: started comes once one does. The
// gate's own ends go to it only once the others have left: what it sends must not be the
// supervisor's to close (ipc.Conn.SendOnly).
func (g *gateHost) connect(space transport.SpaceID, last *ipc.Conn, tell func(ipc.Message) error) (*ipc.Conn, error) {
	g.mu.Lock()
	conn := g.conn
	g.mu.Unlock()
	if conn == nil || conn == last {
		return last, nil
	}
	data, err := ipc.NewPair()
	if err != nil {
		return last, err
	}
	control, err := ipc.NewPair()
	if err != nil {
		ipc.Message{Files: data[:]}.CloseFiles()
		return last, err
	}
	theirs := [2]*os.File{data[0], control[0]}
	defer ipc.Message{Files: theirs[:]}.CloseFiles()
	m := ipc.Message{Kind: ipc.KindGate, Files: []*os.File{data[1], control[1]}}
	err = tell(m)
	m.CloseFiles()
	if err != nil {
		return last, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conn == conn { // else another gate's start is told next
		g.send(gate.WorkerMessage(space, theirs))
	}
	return conn, nil
}

func (g *gateHost) bind(l Listener) (*os.File, error) {
	socket, err := bind(g.opts.Transports, l)
	if err != nil || g.confine == nil {
		return socket, err
	}
	if err := aroundTunnel(socket, l.Interface); err != nil {
		_ = socket.Close()
		return nil, err
	}
	return socket, nil
}

// aroundTunnel marks the socket as thinkpol's, and with it each connection it accepts.
func aroundTunnel(socket *os.File, by string) error {
	raw, err := socket.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	err = raw.Control(func(fd uintptr) {
		serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, routetable.Mark)
		if serr == nil && by != "" {
			serr = unix.BindToDevice(int(fd), by)
		}
	})
	return errors.Join(err, os.NewSyscallError("setsockopt", serr))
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
func (s *Supervisor) checkListeners(ls []Listener) (good []Listener, reach firewall.Reach, refused error) {
	for _, l := range ls {
		if err := s.checkListener(l, &reach); err != nil {
			refused = errors.Join(refused, fmt.Errorf("supervisor: listener %s %s: %w", l.Transport, l.Address, err))
			continue
		}
		good = append(good, l)
	}
	return good, reach, refused
}

func (s *Supervisor) checkListener(l Listener, reach *firewall.Reach) error {
	ap, err := netip.ParseAddrPort(l.Address)
	if err != nil {
		return err
	}
	if ap.Port() >= MasqueradePorts[0] && ap.Port() <= MasqueradePorts[1] {
		return fmt.Errorf("port inside the masquerade range %d-%d", MasqueradePorts[0], MasqueradePorts[1])
	}
	return addReach(reach, s.opts.Transports, l)
}

// addReach adds what the gate needs of the network for l.
func addReach(reach *firewall.Reach, reg *transport.Registry, l Listener) error {
	ap, err := netip.ParseAddrPort(l.Address)
	if err != nil {
		return err
	}
	t, _ := reg.Get(l.Transport)
	switch t := t.(type) {
	case transport.PacketRoutable:
		reach.UDP = append(reach.UDP, ap)
	case transport.StreamRoutable:
		site, err := t.Target(l.Settings)
		if err != nil {
			return err
		}
		reach.Sites, reach.TCP = append(reach.Sites, site), append(reach.TCP, ap)
	default:
		return errors.New("no transport for a shared listener")
	}
	return nil
}

// openTo lets the gate's user reach that and no more.
func (s *Supervisor) openTo(reach firewall.Reach) error {
	s.setMu.Lock()
	defer s.setMu.Unlock()
	s.mu.Lock()
	was, before, closed := s.gateReach, s.spaceEgresses(), s.closed
	s.gateReach = reach
	s.mu.Unlock()
	if closed {
		return errors.New("supervisor: closed")
	}
	if was.Equal(reach) {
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
