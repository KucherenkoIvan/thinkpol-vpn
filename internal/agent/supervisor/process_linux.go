//go:build linux && !android

package supervisor

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
)

// workerAmbientCaps are the capabilities a worker carries across exec: SYS_ADMIN for
// the sandbox's mounts and pivot_root, SETPCAP to drop the bounding set afterwards
// (the sandbox then drops both), NET_ADMIN for its TUN, routes and nftables, NET_RAW
// for the data plane and NET_BIND_SERVICE for its DNS resolver on port 53.
var workerAmbientCaps = []uintptr{
	unix.CAP_SYS_ADMIN, unix.CAP_SETPCAP, unix.CAP_NET_ADMIN, unix.CAP_NET_RAW, unix.CAP_NET_BIND_SERVICE,
}

func (s *Supervisor) supervise(w *worker) {
	defer close(w.done)
	log := s.log.With("space", w.space.String(), "link", w.link)
	var delay time.Duration
	for {
		started := s.opts.now()
		err := s.run(w, log)
		w.mu.Lock()
		w.pid, w.ready = 0, false
		if err != nil {
			w.lastExit, w.lastExitReason = err.Error(), exitReason(err)
		}
		w.mu.Unlock()
		w.reported(nil)
		if w.ctx.Err() != nil {
			log.Info("worker stopped", "err", err)
			return
		}
		delay = s.opts.Backoff.next(delay, s.opts.now().Sub(started))
		w.mu.Lock()
		w.nextStart = s.opts.now().Add(delay)
		w.mu.Unlock()
		log.Warn("worker exited, restarting", "err", err, "in", delay)
		select {
		case <-w.ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// run returns why the process ended: nil only when it exited cleanly after Stop.
func (s *Supervisor) run(w *worker, log *slog.Logger) error {
	control, child, err := ipc.NewChild()
	if err != nil {
		return exitWith(ExitSpawnFailed, err)
	}
	defer func() { _ = control.Close() }()

	p, err := s.startWorker(w, child)
	if err != nil {
		return exitWith(ExitSpawnFailed, err)
	}
	defer func() {
		p.kill()
		if p.netns != nil {
			_ = p.netns.Close()
		}
	}()
	log = s.markStarted(w, p, log)

	wired, err := s.iso.wire(w, p)
	defer func() {
		if err := wired.unwire(); err != nil {
			log.Error("unwiring the worker's namespace", "err", err)
		}
	}()
	if err != nil {
		return exitWith(ExitSpawnFailed, fmt.Errorf("wire the namespace: %w", err))
	}

	sn := newSession(s, w, p, wired, control, log)
	if stopped, err := sn.awaitReady(); stopped || err != nil {
		return exitWith(ExitNotReady, err)
	}
	return sn.serve()
}

func (s *Supervisor) startWorker(w *worker, child *os.File) (*process, error) {
	cmd := exec.Command(s.opts.Command[0], append(slices.Clone(s.opts.Command[1:]), "-space", w.space.String())...)
	if cmd.Path == selfExe {
		cmd.Args[0] = "thinkpol"
	}
	cmd.Env = s.opts.Env
	cmd.Dir = "/"
	var out io.Writer = w.output
	if s.opts.Output != nil {
		if extra := s.opts.Output(w.space); extra != nil {
			out = io.MultiWriter(w.output, extra)
		}
	}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.ExtraFiles = []*os.File{child} // ControlFD
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = s.iso.sysProcAttr(w)
	startCmd := start
	if s.iso.holdsNS() {
		startCmd = startHoldingNS
	}
	p, err := startCmd(cmd)
	_ = child.Close()
	if err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}
	return p, nil
}

func (s *Supervisor) markStarted(w *worker, p *process, log *slog.Logger) *slog.Logger {
	w.mu.Lock()
	w.pid = p.pid
	w.starts++
	w.startedAt = s.opts.now()
	w.nextStart = time.Time{}
	w.mu.Unlock()
	log = log.With("pid", p.pid)
	log.Info("worker started")
	return log
}

// awaitExit is false if it had to kill the process.
func (s *Supervisor) awaitExit(p *process) bool {
	timer := time.NewTimer(s.opts.StopTimeout)
	defer timer.Stop()
	select {
	case <-p.gone:
		return true
	case <-timer.C:
		p.kill()
		return false
	}
}

type process struct {
	cmd *exec.Cmd
	pid int
	// netns is nil where the process's network namespace is the supervisor's
	// own.
	netns *os.File
	gone  chan struct{} // closed once reaped
	err   error         // Wait's result, set before gone closes
}

// forkMu serializes worker starts. Go writes a child's
// /proc/<pid>/{uid_map,setgroups,gid_map} through fds opened without O_CLOEXEC after
// its clone, and lets several forks run at once (syscall.acquireForkLock), so a worker
// cloned meanwhile would inherit another worker's uid_map, open read-write. Every fork
// in the process with SysProcAttr UidMappings or GidMappings must Start under forkMu.
// A Start stuck on its exec holds up every worker start.
var forkMu sync.Mutex

func startLocked(cmd *exec.Cmd) error {
	forkMu.Lock()
	defer forkMu.Unlock()
	return cmd.Start()
}

// start starts cmd from a goroutine locked to its OS thread for the process's whole
// life: the parent-death signal fires when the thread that forked the child exits.
func start(cmd *exec.Cmd) (*process, error) { return startOpening(cmd, nil) }

// startHoldingNS opens the child's network namespace before Wait can reap it, so the
// pid can't be recycled under the open.
func startHoldingNS(cmd *exec.Cmd) (*process, error) {
	return startOpening(cmd, func(pid int) (*os.File, error) {
		return os.Open(fmt.Sprintf("/proc/%d/ns/net", pid))
	})
}

func startOpening(cmd *exec.Cmd, openNS func(pid int) (*os.File, error)) (*process, error) {
	p := &process{cmd: cmd, gone: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		err := startLocked(cmd)
		if err != nil {
			runtime.UnlockOSThread()
			started <- err
			close(p.gone)
			return
		}
		p.pid = cmd.Process.Pid
		if openNS != nil {
			p.netns, p.err = openNS(p.pid)
		}
		started <- p.err
		if p.err != nil {
			_ = cmd.Process.Kill()
		}
		p.err = cmd.Wait()
		runtime.UnlockOSThread()
		close(p.gone)
	}()
	if err := <-started; err != nil {
		<-p.gone // let Wait reap it
		return nil, err
	}
	return p, nil
}

// startConfined has a thinkpol command run as uid, without rights, and returns too the pipe
// that it writes on: its socket sends us nothing, so no descriptor of its choice is ever ours.
func startConfined(command string, uid uint32, log *slog.Logger) (p *process, conn *ipc.Conn, says *os.File, err error) {
	if err := program.KillUser(uid); err != nil {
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
	cmd := exec.Command(selfExe, command)
	cmd.Args[0] = "thinkpol"
	cmd.Env, cmd.Dir = []string{}, "/"
	out := &program.Output{Log: log}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.ExtraFiles = []*os.File{child, theirs} // ControlFD, SaysFD
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = program.ProcAttr(uid)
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

func (p *process) kill() {
	select {
	case <-p.gone:
	default:
		_ = p.cmd.Process.Kill()
		<-p.gone
	}
}

// exit is never nil: the process wasn't asked to end.
func (p *process) exit() error {
	if p.err == nil {
		return errors.New("exited")
	}
	return p.err
}
