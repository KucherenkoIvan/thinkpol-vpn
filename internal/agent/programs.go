package agent

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net"
	"os"
	"slices"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
)

const (
	programsDir = "/run/thinkpol-programs"
	// programUIDBase is the first program's user and group, above the workers'
	// (supervisor.DefaultUIDBase).
	programUIDBase = 2_000_310_000
)

// ProgramDown is a transport's program that doesn't run.
type ProgramDown struct {
	Transport string
	Reason    program.Reason
}

// programSink is told when a transport's program runs and when it no longer does.
type programSink interface {
	programUp(ctx context.Context, name string, dial program.Dial) error
	programDown(name string, why error)
}

// programUIDs gives each of the paths' programs a user, by name.
func programUIDs(paths map[string]string) map[string]uint32 {
	uids := map[string]uint32{}
	for i, name := range slices.Sorted(maps.Keys(paths)) {
		uids[name] = programUIDBase + uint32(i) //nolint:gosec // a file of 64 KiB names no 4 billion
	}
	return uids
}

func programUserIDs(paths map[string]string) []uint32 {
	return slices.Sorted(maps.Values(programUIDs(paths)))
}

// runPrograms keeps the programs at paths running until stop, after which nothing of
// them does. users nil lets nobody around a tunnel.
func runPrograms(ctx context.Context, paths map[string]string, log *slog.Logger, r *report, users *programUsers, sink programSink) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	_ = os.RemoveAll(programsDir) // a killed thinkpol's: another program may have its user now
	var running sync.WaitGroup
	for name, uid := range programUIDs(paths) {
		p := program.Program{Path: paths[name], Dir: programsDir, Log: log.With("transport", name), UID: uid}
		if users != nil {
			p.Pass = func(on bool) error { return users.pass(ctx, uid, on, log) }
		}
		up := func(dial program.Dial) error {
			if err := sink.programUp(ctx, name, dial); err != nil {
				return err
			}
			r.programRuns(name)
			return nil
		}
		down := func(why error) {
			sink.programDown(name, why)
			r.programEnded(name, why)
		}
		running.Go(func() { p.Keep(ctx, up, down) })
	}
	return func() { cancel(); running.Wait() }
}

func (p *report) programRuns(name string) {
	p.set(func(p *report) { delete(p.programsDown, name) })
}

func (p *report) programEnded(name string, why error) {
	end := (*program.EndError)(nil)
	if !errors.As(why, &end) {
		return
	}
	p.set(func(p *report) {
		if p.programsDown == nil {
			p.programsDown = map[string]program.Reason{}
		}
		p.programsDown[name] = end.Reason
	})
}

func (p *report) downPrograms() []ProgramDown {
	var out []ProgramDown
	for _, name := range slices.Sorted(maps.Keys(p.programsDown)) {
		out = append(out, ProgramDown{name, p.programsDown[name]})
	}
	return out
}

func isProgram(reg *transport.Registry, name string) bool {
	t, _ := reg.Get(name)
	_, is := t.(transport.SelfRouted)
	return is
}

// supervisedPrograms has the spaces' workers use the programs.
type supervisedPrograms struct {
	set func(name string, dial func() (net.Conn, error), why string) // Supervisor.SetProgram
}

func (s supervisedPrograms) programUp(_ context.Context, name string, dial program.Dial) error {
	s.set(name, dial, "")
	return nil
}

func (s supervisedPrograms) programDown(name string, why error) { s.set(name, nil, why.Error()) }

// attachedPrograms has a registry's transports use the programs in this process.
type attachedPrograms struct{ reg *transport.Registry }

func (a attachedPrograms) transport(name string) *program.Transport {
	t, _ := a.reg.Get(name)
	return t.(*program.Transport)
}

func (a attachedPrograms) programUp(ctx context.Context, name string, dial program.Dial) error {
	c, err := dial()
	if err != nil {
		return err
	}
	return a.transport(name).Attach(ctx, c)
}

func (a attachedPrograms) programDown(name string, why error) { a.transport(name).Detach(why) }

// programUsers lets the users of the programs that run around the tunnel: through the
// firewall and by the route table, while there is one.
type programUsers struct {
	let func(users []uint32) error // DeviceHost.PassUsers

	mu      sync.Mutex
	running []uint32
	routes  *routeTable
}

func newProgramUsers(cfg Config, h DeviceHost) *programUsers {
	if len(cfg.Programs) == 0 || cfg.RouteScope == routetable.RouteScopeOverlay {
		return nil
	}
	return &programUsers{let: h.PassUsers}
}

func (u *programUsers) pass(ctx context.Context, uid uint32, on bool, log *slog.Logger) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	running := slices.DeleteFunc(slices.Clone(u.running), func(o uint32) bool { return o == uid })
	if on {
		running = append(running, uid)
		slices.Sort(running)
	}
	u.running = running
	if u.routes != nil {
		if err := u.routes.SetUsers(context.WithoutCancel(ctx), running); err != nil {
			log.Warn("the route table takes a transport's program later", "err", err) // it keeps trying
		}
	}
	return u.let(running)
}

func (u *programUsers) follow(routes *routeTable) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.routes = routes
	_ = routes.SetUsers(context.Background(), u.running) // kept for the first Enforce
}
