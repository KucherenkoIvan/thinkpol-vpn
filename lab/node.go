package lab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Node is a running node of a lab.
type Node struct {
	Name  string
	spec  NodeSpec
	lab   *Lab
	addrs map[string]NodeAddr // by network
	// container: a confined node of a test on the host, a real container.
	container bool
	// hubsShare: its commands run on the hub's share of the CPU, not on its lab's.
	hubsShare bool
}

func (n *Node) dir() string    { return n.lab.dir() + "/" + n.Name }
func (n *Node) cgroup() string { return n.lab.cgroup() + "/" + n.Name }

// Interface is the name of the node's interface on a network (eth0, …), ""
// if it isn't on it.
func (n *Node) Interface(network string) string {
	if i := slices.Index(n.spec.Networks, network); i >= 0 {
		return fmt.Sprintf("eth%d", i)
	}
	return ""
}

// port is the switch's end of the node's link to a network.
func (n *Node) port(network string) string {
	return fmt.Sprintf("p%d-%s", n.lab.Topology.nodeIndex(n.Name), n.Interface(network))
}

// networkAt is the network of the node's interface with this index, "" if
// it is none of the lab's.
func (n *Node) networkAt(ifindex int) string {
	if i := ifindex - firstIndex; i >= 0 && i < len(n.spec.Networks) {
		return n.spec.Networks[i]
	}
	return ""
}

// NodeAddr is a node's addresses on one network.
type NodeAddr struct {
	IPv4 netip.Addr
	IPv6 netip.Addr
}

// Addr returns the node's addresses on a network; a network the node isn't
// on is a bug in the test and panics.
func (n *Node) Addr(network string) NodeAddr {
	a, ok := n.addrs[network]
	if !ok {
		panic(fmt.Sprintf("lab: node %s is not on network %q", n.Name, network))
	}
	return a
}

// IPv4 is the node's IPv4 address on a network.
func (n *Node) IPv4(network string) netip.Addr { return n.Addr(network).IPv4 }

// IPv6 is the node's IPv6 address on a network.
func (n *Node) IPv6(network string) netip.Addr { return n.Addr(network).IPv6 }

// execTimeout bounds MustExec and WriteFile; use Exec with a context for
// longer commands.
const execTimeout = 2 * time.Minute

// Exec runs a command in the node and waits for it. A non-zero exit is an
// error; the Result is filled in either way.
func (n *Node) Exec(ctx context.Context, args ...string) (Result, error) {
	return n.exec(ctx, nil, args...)
}

func (n *Node) exec(ctx context.Context, stdin io.Reader, args ...string) (Result, error) {
	cmd := n.command(args...)
	res, err := run(ctx, stdin, cmd.Args[0], cmd.Args[1:]...)
	switch {
	case err != nil && res.ExitCode != 0:
		return res, fmt.Errorf("%s: %s: exit %d: %s", n.Name, describe(args[0], args[1:]), res.ExitCode, strings.TrimSpace(res.Stderr))
	case err != nil:
		return res, fmt.Errorf("%s: %w", n.Name, err)
	}
	return res, nil
}

// command is the command that runs args in the node: in all its namespaces
// and its cgroup (see hubsShare), which for systemd's is where systemd keeps itself. Of
// this process's environment it gets the lab's settings only. The shell that
// forks it into the node's pid namespace is outside of it: nsenter's own fork
// would stop with a process a test stops, and miss its death.
func (n *Node) command(args ...string) *exec.Cmd {
	if n.container {
		return exec.Command("docker", append([]string{"exec", "-i", n.containerName()}, args...)...)
	}
	cgroup := n.cgroup()
	if n.hubsShare {
		cgroup = "/sys/fs/cgroup/hub"
	}
	const enter = `read -r pid < "$0/pid"
{ echo 0 > "$1/cgroup.procs"; } 2>/dev/null || echo 0 > "$1/init.scope/cgroup.procs"
shift
exec nsenter -t "$pid" -a -F sh -c 'exec 3<&0; "$@" <&3 3<&- & exec 3<&-; wait $!' sh env -i "$@"`
	enterArgs := []string{"sh", "-c", enter, n.dir(), cgroup, "PATH=" + nodePath, "HOME=/root", "THINKPOL_LAB=1"}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "THINKPOL_LAB_") {
			enterArgs = append(enterArgs, kv)
		}
	}
	cmd := inHub(append(enterArgs, args...)...)
	return exec.Command(cmd[0], cmd[1:]...)
}

// MustExec runs a command in the node, fails the test unless it exits 0,
// and returns its stdout.
func (n *Node) MustExec(t testing.TB, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
	defer cancel()
	res, err := n.Exec(ctx, args...)
	if err != nil {
		t.Fatalf("%v\nstdout:\n%s", err, res.Stdout)
	}
	return res.Stdout
}

// WriteFile writes a file in the node, creating its directory.
func (n *Node) WriteFile(t testing.TB, path string, data []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
	defer cancel()
	script := `mkdir -p "$(dirname "$1")" && cat > "$1"`
	if _, err := n.exec(ctx, bytes.NewReader(data), "sh", "-ec", script, "sh", path); err != nil {
		t.Fatal(err)
	}
}

// Restart reboots a node that runs systemd: systemd halts what runs, the
// node starts again on its disk with a fresh /run and network namespace,
// and Restart returns once systemd has booted. The kernel's boot id stays.
func (n *Node) Restart(ctx context.Context) error {
	var script strings.Builder
	// SIGRTMIN+3, systemd's halt. The switch's end of a link goes with the
	// node's namespace, but not at once.
	fmt.Fprintf(&script, "read -r pid < %[1]s/pid\nkill -37 \"$pid\"\nflock %[1]s/alive true\nfind %s -depth -type d -exec rmdir {} +\n", n.dir(), n.cgroup())
	for _, network := range n.spec.Networks {
		fmt.Fprintf(&script, "ip -n %s link del %s 2>/dev/null || :\n", n.lab.id, n.port(network))
	}
	script.WriteString(startNodes(n))
	if _, err := hubScript(ctx, script.String()); err != nil {
		return fmt.Errorf("%s: restart: %w", n.Name, err)
	}
	return n.WaitBooted(ctx)
}

// WaitBooted waits until systemd in a node that runs it has booted: its
// state is running or degraded (a unit failed). Any other state is an
// error.
func (n *Node) WaitBooted(ctx context.Context) error {
	for {
		// --wait returns once the boot is done, but fails until systemd
		// answers on its bus at all, which nothing announces.
		res, _ := n.Exec(ctx, "systemctl", "is-system-running", "--wait")
		switch state := strings.TrimSpace(res.Stdout); state {
		case "running", "degraded":
			return nil
		case "", "offline", "unknown":
		default:
			return fmt.Errorf("%s: systemd booted %s", n.Name, state)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: systemd not booted: %w", n.Name, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

var processSeq atomic.Uint64

// Process is a command running in a node in the background.
type Process struct {
	node    *Node
	pidFile string
	cmd     *exec.Cmd
	out     *syncBuffer
	done    chan struct{}
	err     error
	stop    sync.Once
}

// Start runs a command in the node in the background. It is stopped when the
// test ends, and its output goes to the test log if the test failed.
func (n *Node) Start(t testing.TB, args ...string) *Process {
	t.Helper()
	out := &syncBuffer{}
	p, err := n.spawn(out, out, args...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = p.Stop()
		if t.Failed() {
			t.Logf("%s: %s:\n%s", n.Name, strings.Join(args, " "), p.Output())
		}
	})
	return p
}

// spawn starts a command in the node, which records its pid so that Stop
// can signal it.
func (n *Node) spawn(stdout, stderr io.Writer, args ...string) (*Process, error) {
	pidFile := fmt.Sprintf("/run/lab/proc-%d.pid", processSeq.Add(1))
	script := `mkdir -p /run/lab && echo $$ > "$0" && exec "$@"`
	cmd := n.command(append([]string{"sh", "-c", script, pidFile}, args...)...)
	cmd.WaitDelay = outputGrace
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	p := &Process{node: n, pidFile: pidFile, cmd: cmd, done: make(chan struct{})}
	if b, ok := stdout.(*syncBuffer); ok {
		p.out = b
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%s: start %s: %w", n.Name, strings.Join(args, " "), err)
	}
	go func() {
		// A process it left behind may hold its output open: not its error.
		if p.err = cmd.Wait(); errors.Is(p.err, exec.ErrWaitDelay) {
			p.err = nil
		}
		close(p.done)
	}()
	return p, nil
}

// Done is closed when the process has exited.
func (p *Process) Done() <-chan struct{} { return p.done }

// Err is the process's exit error, once Done is closed.
func (p *Process) Err() error {
	<-p.done
	return p.err
}

// Output is what the process wrote to stdout and stderr so far.
func (p *Process) Output() string {
	if p.out == nil {
		return ""
	}
	return p.out.String()
}

// Stop sends SIGTERM, then SIGKILL after five seconds, and waits for the
// process to exit. It returns the exit error, which after a signal is
// usually non-nil.
func (p *Process) Stop() error {
	p.stop.Do(func() {
		select {
		case <-p.done:
			return
		default:
		}
		p.signal("TERM")
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			p.signal("KILL")
			select {
			case <-p.done:
			case <-time.After(5 * time.Second):
				_ = p.cmd.Process.Kill()
				<-p.done
			}
		}
	})
	<-p.done
	return p.err
}

// signal waits briefly for the pid file: a process stopped right after
// Start may not have written it yet.
func (p *Process) signal(sig string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	script := `for i in $(seq 50); do [ -s "$0" ] && exec kill -` + sig + ` "$(cat "$0")"; sleep 0.1; done`
	_, _ = p.node.Exec(ctx, "sh", "-c", script, p.pidFile)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
