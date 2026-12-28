package agent

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net"
	"slices"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/plugins"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

// PluginStatus is a transport's program: running, down for a reason, or neither while
// nothing has it run.
type PluginStatus struct {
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

// runPrograms keeps the programs at paths running until stop, after which nothing of
// them does. users nil lets nobody around a tunnel.
func runPrograms(ctx context.Context, paths map[string]string, log *slog.Logger, r *report, users *host.Users, sink programSink) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	r.programsIdle(paths)
	plugins.ClearRuns()
	var running sync.WaitGroup
	for name, p := range plugins.Programs(paths, log) {
		if users != nil {
			p.Pass = func(on bool) error { return users.Pass(ctx, p.UID, on, log) }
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
		p.programs = map[string]PluginStatus{}
		for name := range paths {
			p.programs[name] = PluginStatus{Transport: name}
		}
	})
}

func (p *report) programRuns(name, version string) {
	p.set(func(p *report) { p.programs[name] = PluginStatus{Transport: name, Version: version, Running: true} })
}

func (p *report) programEnded(name string, why error) {
	end := (*program.EndError)(nil)
	if !errors.As(why, &end) {
		return
	}
	p.set(func(p *report) {
		p.programs[name] = PluginStatus{Transport: name, Version: p.programs[name].Version, Down: end.Reason}
	})
}

func (p *report) allPlugins() []PluginStatus {
	var out []PluginStatus
	for _, name := range slices.Sorted(maps.Keys(p.programs)) {
		out = append(out, p.programs[name])
	}
	return out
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
