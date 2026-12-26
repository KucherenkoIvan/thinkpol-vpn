package program

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"github.com/hashicorp/go-plugin/runner"

	"github.com/KucherenkoIvan/thinkpol-vpn/transportplugin"
)

const (
	startWithin = 10 * time.Second
	endWithin   = 2 * time.Second
	checkEvery  = 10 * time.Second

	firstPause = 500 * time.Millisecond
	maxPause   = 30 * time.Second
	// steadyAfter is how long a program ran if its next pause is the first again.
	steadyAfter = time.Minute
)

// Program is a transport plugin's program.
type Program struct {
	Path string
	// Dir is where each run gets a directory of its own, for its socket and
	// anything else it writes.
	Dir string
	Log *slog.Logger
}

// Dial connects to a running program.
type Dial func() (net.Conn, error)

// Keep runs the program until ctx ends, and starts it again whenever it ends. up is
// called each time it runs, and down with the reason each time it no longer does.
func (p *Program) Keep(ctx context.Context, up func(Dial) error, down func(why error)) {
	var pause time.Duration
	for {
		began := time.Now()
		err := p.Run(ctx, up)
		if ctx.Err() != nil {
			down(errNotRunning)
			return
		}
		if pause = min(2*pause, maxPause); pause == 0 || time.Since(began) >= steadyAfter {
			pause = firstPause
		}
		p.Log.Warn("a transport's program ended", "program", p.Path, "why", err, "startedAgainIn", pause)
		down(fmt.Errorf("its program ended: %w", err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

// Run starts the program once and returns why it ended. Nothing of it is left then.
func (p *Program) Run(ctx context.Context, up func(Dial) error) error {
	dir, err := os.MkdirTemp(p.Dir, "run-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	out := &output{log: p.Log.With("program", p.Path)}
	var proc *process
	client := plugin.NewClient(&plugin.ClientConfig{
		HandshakeConfig:  transportplugin.Handshake,
		Plugins:          plugin.PluginSet{},
		AllowedProtocols: []plugin.Protocol{plugin.ProtocolGRPC},
		GRPCDialOptions:  dialOptions(),
		SkipHostEnv:      true,
		StartTimeout:     startWithin,
		UnixSocketConfig: &plugin.UnixSocketConfig{TempDir: dir},
		Logger:           hclog.NewNullLogger(),
		Stderr:           out, SyncStdout: out, SyncStderr: out,
		RunnerFunc: func(_ hclog.Logger, spec *exec.Cmd, _ string) (runner.Runner, error) {
			cmd := exec.Command(p.Path)
			cmd.Dir = dir
			cmd.Env = append(spec.Env, plugin.EnvUnixSocketDir+"="+dir, "PATH=/usr/local/bin:/usr/bin:/bin", "HOME="+dir, "TMPDIR="+dir)
			proc = &process{cmd: cmd, gone: make(chan struct{})}
			return proc, nil
		},
	})
	defer func() {
		if proc != nil && proc.started {
			proc.end(endWithin)
			client.Kill() // what go-plugin has left of it
		}
	}()

	ended := func(err error) error {
		if proc == nil || !proc.started {
			return err
		}
		select {
		case <-proc.gone:
			client.Kill() // reads the output to its end
			err = proc.why()
		default:
		}
		if last := out.lastLine(); last != "" {
			err = fmt.Errorf("%w (it said: %s)", err, last)
		}
		return err
	}
	address, err := client.Start()
	if err != nil {
		return ended(fmt.Errorf("it didn't start as a transport plugin: %w", err))
	}
	dial, err := dialer(dir, address)
	if err != nil {
		return err
	}
	if err := p.watch(ctx, client, proc, func() error { return up(dial) }); err != nil {
		return ended(err)
	}
	return nil
}

// dialer refuses an address that others could serve or reach.
func dialer(dir string, address net.Addr) (Dial, error) {
	if address.Network() != "unix" || !filepath.IsAbs(address.String()) {
		return nil, fmt.Errorf("it serves %s %s, not a Unix socket", address.Network(), address)
	}
	in, err := filepath.EvalSymlinks(filepath.Dir(address.String()))
	if err != nil {
		return nil, err
	}
	own, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if rel, err := filepath.Rel(own, in); err != nil || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("its socket %s is outside %s", address, plugin.EnvUnixSocketDir)
	}
	return func() (net.Conn, error) {
		return net.DialTimeout("unix", address.String(), AnswerWithin)
	}, nil
}

// watch returns why the program has to end, or has ended.
func (p *Program) watch(ctx context.Context, client *plugin.Client, proc *process, up func() error) error {
	served, err := client.Client() // go-plugin's own connection, which takes the output of a Go program
	if err != nil {
		return err
	}
	conn := served.(*plugin.GRPCClient).Conn
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-proc.gone
		cancel()
	}()
	about, err := describe(ctx, conn)
	if err != nil {
		return err
	}
	p.Log.Info("a transport's program runs", "program", p.Path, "pid", proc.ID(), "name", about.GetName(), "version", about.GetVersion())
	if err := up(); err != nil {
		return err
	}
	tick := time.NewTicker(checkEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return errors.New("stopped")
		case <-tick.C:
		}
		if _, err := describe(ctx, conn); err != nil {
			return err
		}
	}
}
