package program

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"sync"
	"time"
)

const settle = 500 * time.Millisecond

// process is go-plugin's Runner: its own hands the program the host's standard input
// and waits without end for one that is frozen.
type process struct {
	cmd *exec.Cmd
	// stop ends its standard input, also while go-plugin still waits for it to start.
	stop <-chan struct{}
	// life is the other end of its standard input.
	life        *os.File
	out, errOut *os.File

	started bool
	// ending is set once it was told to end, itself if it had ended before.
	ending, itself bool
	gone           chan struct{} // closed once it's reaped
	err            error         // how it exited, set before gone closes
}

func (p *process) Start(context.Context) error {
	var theirs, ours []*os.File
	closeAll := func(files []*os.File) {
		for _, f := range files {
			_ = f.Close()
		}
	}
	defer func() { closeAll(theirs) }()
	for i := range 3 {
		r, w, err := os.Pipe()
		if err != nil {
			closeAll(ours)
			return err
		}
		if i > 0 {
			r, w = w, r
		}
		theirs, ours = append(theirs, r), append(ours, w)
	}
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = theirs[0], theirs[1], theirs[2]
	p.life, p.out, p.errOut = ours[0], ours[1], ours[2]

	started := make(chan error)
	go func() {
		// Linux kills it when the thread that started it ends.
		runtime.LockOSThread()
		err := p.cmd.Start()
		started <- err
		if err == nil {
			p.err = p.cmd.Wait()
			close(p.gone)
		}
	}()
	if err := <-started; err != nil {
		closeAll(ours)
		return err
	}
	p.started = true
	go func() {
		select {
		case <-p.stop:
			_ = p.life.Close()
		case <-p.gone:
		}
	}()
	return nil
}

// endedItself waits a little: its connection and its output end before it does.
func (p *process) endedItself() bool {
	if !p.ending {
		select {
		case <-p.gone:
			p.itself = true
		case <-time.After(settle):
		}
	}
	return p.itself
}

// end gives the program within to end once its standard input has.
func (p *process) end(within time.Duration) {
	p.ending = true
	_ = p.life.Close()
	select {
	case <-p.gone:
	case <-time.After(within):
		_ = p.cmd.Process.Kill()
		<-p.gone
	}
	// What else holds its output open doesn't hold thinkpol up.
	soon := time.Now().Add(time.Second)
	_ = p.out.SetReadDeadline(soon)
	_ = p.errOut.SetReadDeadline(soon)
}

func (p *process) Kill(context.Context) error {
	p.endedItself()
	p.end(0)
	return nil
}

func (p *process) Wait(context.Context) error {
	<-p.gone
	_ = p.out.Close()
	_ = p.errOut.Close()
	return p.err
}

func (p *process) why() error {
	if p.err != nil {
		return p.err
	}
	return errors.New("it exited")
}

func (p *process) ID() string {
	if !p.started {
		return ""
	}
	return strconv.Itoa(p.cmd.Process.Pid)
}

func (p *process) Name() string                    { return p.cmd.Path }
func (p *process) Stdout() io.ReadCloser           { return p.out }
func (p *process) Stderr() io.ReadCloser           { return p.errOut }
func (p *process) Diagnose(context.Context) string { return "" }

func (p *process) PluginToHost(network, address string) (string, string, error) {
	return network, address, nil
}

func (p *process) HostToPlugin(network, address string) (string, string, error) {
	return network, address, nil
}

const (
	maxLine = 1 << 10
	// linesEvery and linesFor bound what a program writes into the log.
	linesEvery = 20
	linesFor   = 10 * time.Second
)

// Output logs what a less trusted process writes, line by line.
type Output struct {
	Log *slog.Logger

	mu    sync.Mutex
	line  []byte
	since time.Time
	lines int
}

func (o *Output) Write(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(b)
	for len(b) > 0 {
		part, rest, whole := bytes.Cut(b, []byte{'\n'})
		o.line = append(o.line, part[:min(len(part), maxLine-len(o.line))]...)
		if whole {
			o.logLine()
		}
		b = rest
	}
	return n, nil
}

// Says marks a line of the program's own in the log: nobody knows what is in it.
const Says = "a program says"

func (o *Output) logLine() {
	line := string(bytes.TrimSpace(o.line))
	o.line = o.line[:0]
	if line == "" {
		return
	}
	if now := time.Now(); now.Sub(o.since) >= linesFor {
		o.since, o.lines = now, 0
	}
	if o.lines++; o.lines <= linesEvery {
		o.Log.Info(Says, "line", line)
	}
}
