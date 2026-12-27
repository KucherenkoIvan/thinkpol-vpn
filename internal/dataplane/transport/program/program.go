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
	"google.golang.org/grpc"

	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
	"github.com/KucherenkoIvan/thinkpol-vpn/transportplugin"
)

const (
	startWithin = 10 * time.Second
	endWithin   = 2 * time.Second
	// checkEvery is how often a running program is asked to describe itself.
	checkEvery = 10 * time.Second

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
	// UID is the user and group the program alone runs as, confined
	// (RunConfined). Zero, as in tests, is this process's own user, with the
	// file taken as it is.
	UID uint32
	// Pass, if set, lets the user's packets around the tunnel. It is called with
	// true before the program starts and then every 10 seconds, and with false
	// once nothing of it runs.
	Pass func(on bool) error
}

// Reason is why no program runs, in a word that names nothing of the machine's or the
// program's.
type Reason string

const (
	Refused  Reason = "refused"   // others than root could change its file
	NoStart  Reason = "no_start"  // it can't be started, or isn't a transport plugin
	Exited   Reason = "exited"    // by itself
	NoAnswer Reason = "no_answer" // killed: it answered nothing for answerWithin
)

// EndError is what Run returns.
type EndError struct {
	Reason Reason
	Err    error
}

func (e *EndError) Error() string { return e.Err.Error() }
func (e *EndError) Unwrap() error { return e.Err }

// Dial connects to a running program.
type Dial func() (net.Conn, error)

// Up is called once a program runs, with what it says about itself.
type Up func(Dial, *pluginv1.DescribeResponse) error

// Keep runs the program until ctx ends, and starts it again whenever it ends. up is
// called each time it runs, and down with the reason each time it no longer does.
func (p *Program) Keep(ctx context.Context, up Up, down func(why error)) {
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

// Run starts the program once and returns why it ended, an *EndError. Nothing of it is
// left then.
func (p *Program) Run(ctx context.Context, up Up) error {
	fail := func(r Reason, err error) error { return &EndError{r, err} }
	if err := p.checkFile(); err != nil {
		return fail(Refused, err)
	}
	if err := p.killUser(); err != nil {
		return fail(NoStart, err)
	}
	dir, err := p.makeDir()
	if err != nil {
		return fail(NoStart, err)
	}
	defer func() {
		_ = p.as(p.UID, func() error { return os.RemoveAll(dir) }) // what is in it
		_ = os.RemoveAll(dir)
	}()
	if p.Pass != nil {
		if err := p.Pass(true); err != nil {
			return fail(NoStart, err)
		}
		defer func() { _ = p.Pass(false) }()
	}

	r := &run{Program: p, dir: dir, out: output{log: p.Log.With("program", p.Path)}}
	r.client = r.newClient(ctx)
	reason, err := r.serve(ctx, up)
	if r.proc == nil || !r.proc.started {
		return fail(reason, err)
	}
	if ctx.Err() == nil && r.proc.endedItself() {
		err = r.proc.why()
		if reason == NoAnswer {
			reason = Exited
		}
	}
	r.proc.end(endWithin)
	if err := p.killUser(); err != nil {
		p.Log.Error("ending a transport's program", "program", p.Path, "err", err)
	}
	r.client.Kill() // what go-plugin has left of it: the output, read to its end
	return fail(reason, err)
}

// run is one start of the program.
type run struct {
	*Program
	dir    string
	out    output
	client *plugin.Client
	proc   *process // once go-plugin asked for it
	socket string   // once checked
}

func (r *run) newClient(ctx context.Context) *plugin.Client {
	return plugin.NewClient(&plugin.ClientConfig{
		HandshakeConfig:  transportplugin.Handshake,
		Plugins:          plugin.PluginSet{},
		AllowedProtocols: []plugin.Protocol{plugin.ProtocolGRPC},
		GRPCDialOptions: append(dialOptions(), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return r.dial()
		})),
		SkipHostEnv:      true,
		StartTimeout:     startWithin,
		UnixSocketConfig: &plugin.UnixSocketConfig{TempDir: r.dir},
		Logger:           hclog.NewNullLogger(),
		Stderr:           &r.out, SyncStdout: &r.out, SyncStderr: &r.out,
		RunnerFunc: func(_ hclog.Logger, spec *exec.Cmd, _ string) (runner.Runner, error) {
			cmd := r.command()
			cmd.Dir = r.dir
			cmd.Env = append(spec.Env, plugin.EnvUnixSocketDir+"="+r.dir, "PATH=/usr/local/bin:/usr/bin:/bin", "HOME="+r.dir, "TMPDIR="+r.dir)
			r.proc = &process{cmd: cmd, stop: ctx.Done(), gone: make(chan struct{})}
			return r.proc, nil
		},
	})
}

func (r *run) dial() (c net.Conn, err error) {
	if r.socket == "" {
		return nil, errNotRunning
	}
	err = r.as(r.UID, func() error {
		c, err = net.DialTimeout("unix", r.socket, answerWithin)
		return err
	})
	return c, err
}

// makeDir's directory is the program's and root's alone. Root, which may have no
// capability to enter other users' directories, owns it; the program has it by its group.
func (p *Program) makeDir() (dir string, err error) {
	if err := os.MkdirAll(p.Dir, 0o711); err != nil {
		return "", err
	}
	if p.UID == 0 {
		return os.MkdirTemp(p.Dir, "run-")
	}
	if err := os.Chmod(p.Dir, 0o711); err != nil { //nolint:gosec // the program's user passes through it
		return "", err
	}
	err = p.as(0, func() error {
		if dir, err = os.MkdirTemp(p.Dir, "run-"); err != nil {
			return err
		}
		return os.Chmod(dir, 0o770) //nolint:gosec // its group is the program's own
	})
	return dir, err
}

// serve starts the program and returns why it has to end, or has ended.
func (r *run) serve(ctx context.Context, up Up) (Reason, error) {
	address, err := r.client.Start()
	if err != nil {
		return NoStart, fmt.Errorf("it didn't start as a transport plugin: %w", err)
	}
	if err := checkSocket(r.dir, address); err != nil {
		return NoStart, err
	}
	r.socket = address.String()
	served, err := r.client.Client() // its connection also takes the output of a Go program
	if err != nil {
		return NoStart, err
	}
	conn := served.(*plugin.GRPCClient).Conn
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-r.proc.gone:
			cancel()
		case <-ctx.Done():
		}
	}()
	about, err := describe(ctx, conn)
	if err != nil {
		return NoAnswer, err
	}
	r.Log.Info("a transport's program runs", "program", r.Path, "pid", r.proc.ID(), "name", about.GetName(), "version", about.GetVersion())
	if err := up(r.dial, about); err != nil {
		return NoAnswer, err
	}
	tick := time.NewTicker(checkEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return NoAnswer, errors.New("stopped")
		case <-tick.C:
		}
		if _, err := describe(ctx, conn); err != nil {
			return NoAnswer, err
		}
		if r.Pass != nil {
			if err := r.Pass(true); err != nil {
				return NoStart, err
			}
		}
	}
}

// checkSocket refuses an address that others could serve or reach.
func checkSocket(dir string, address net.Addr) error {
	if address.Network() != "unix" {
		return fmt.Errorf("it serves %s %s, not a Unix socket", address.Network(), address)
	}
	if filepath.Dir(address.String()) != dir {
		return fmt.Errorf("its socket %s isn't in %s", address, plugin.EnvUnixSocketDir)
	}
	return nil
}
