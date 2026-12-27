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

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

const (
	programsDir = "/run/thinkpol-programs"
	// programUIDBase is the first program's user and group, above the workers'
	// (supervisor.DefaultUIDBase).
	programUIDBase = 2_000_310_000
	// trialUID is whom a program runs as before it is installed (Plugins.Add): another
	// user than any that runs in service: in a container a run first ends what its user has.
	trialUID = programUIDBase - 1
)

// ProgramStatus is a transport's program: running, down for a reason, or neither while
// nothing has it run.
type ProgramStatus struct {
	Transport string
	Version   string // as the program said last
	Running   bool
	Down      program.Reason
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
	r.programsIdle(paths)
	_ = os.RemoveAll(programsDir) // a killed thinkpol's: another program may have its user now
	var running sync.WaitGroup
	for name, uid := range programUIDs(paths) {
		p := program.Program{Path: paths[name], Dir: programsDir, Log: log.With("transport", name), UID: uid}
		if users != nil {
			p.Pass = func(on bool) error { return users.pass(ctx, uid, on, log) }
		}
		up := func(dial program.Dial, about *pluginv1.DescribeResponse) error {
			if err := sink.programUp(ctx, name, dial); err != nil {
				return err
			}
			r.programRuns(name, about.GetVersion())
			return nil
		}
		down := func(why error) {
			sink.programDown(name, why)
			r.programEnded(name, why)
		}
		running.Go(func() { p.Keep(ctx, up, down) })
	}
	return func() { cancel(); running.Wait(); r.programsIdle(paths) }
}

func (p *report) programsIdle(paths map[string]string) {
	p.set(func(p *report) {
		p.programs = map[string]ProgramStatus{}
		for name := range paths {
			p.programs[name] = ProgramStatus{Transport: name}
		}
	})
}

func (p *report) programRuns(name, version string) {
	p.set(func(p *report) { p.programs[name] = ProgramStatus{Transport: name, Version: version, Running: true} })
}

func (p *report) programEnded(name string, why error) {
	end := (*program.EndError)(nil)
	if !errors.As(why, &end) {
		return
	}
	p.set(func(p *report) {
		p.programs[name] = ProgramStatus{Transport: name, Version: p.programs[name].Version, Down: end.Reason}
	})
}

func (p *report) allPrograms() []ProgramStatus {
	var out []ProgramStatus
	for _, name := range slices.Sorted(maps.Keys(p.programs)) {
		out = append(out, p.programs[name])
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
	// around is whether there is a tunnel to go around: not while the overlay
	// alone is routed.
	around func() bool

	mu      sync.Mutex
	running []uint32
	routes  *routeTable
}

func newProgramUsers(cfg Config, h DeviceHost, around func() bool) *programUsers {
	if len(cfg.Programs) == 0 {
		return nil
	}
	return &programUsers{let: h.PassUsers, around: around}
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
	return u.letOut()
}

func (u *programUsers) letOut() error {
	if !u.around() {
		return nil // the firewall forgets those from before
	}
	return u.let(u.running)
}

func (u *programUsers) follow(routes *routeTable, log *slog.Logger) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.routes = routes
	_ = routes.SetUsers(context.Background(), u.running) // kept for the first Enforce
	if len(u.running) > 0 {
		if err := u.letOut(); err != nil {
			log.Warn("letting the transports' programs around the tunnel failed; their next renewal tries again", "err", err)
		}
	}
}
