package lab

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Paths inside the hub and every node.
const (
	// BinDir holds the run's binaries: thinkpol and the lab's tools.
	BinDir = "/opt/thinkpol/bin"
	// SrcDir holds the checkout, which is at its own path too.
	SrcDir = "/src"
	// RealTimersDir has a thinkpol with WireGuard's real timers and the real quiet time.
	RealTimersDir = BinDir + "/real"
)

// Environment the runner gives what it starts.
const (
	// mountsEnv, in the hub, lists what every node gets of its mounts.
	mountsEnv = "THINKPOL_LAB_MOUNTS"
	// HubEnv names the hub for lab tests that run on the host (TestContainer…),
	// and hubImageEnv its image. Unset in the hub.
	HubEnv      = "THINKPOL_LAB_HUB"
	hubImageEnv = "THINKPOL_LAB_IMAGE"
)

// labelRoot, on every container the lab starts, is the checkout that
// started it.
const labelRoot = "org.thinkpol.labhub.root"

// Hub is the one container a run's labs live in. It has no network: a lab's
// nodes are namespaces inside it (node.sh), so nothing a test does reaches
// the host or another run.
type Hub struct {
	Name, Image, Arch string

	root string
	tmp  string // the run's binaries, and go's work directory, under lab/.run
}

// StartHub builds the image (once per Dockerfile) and the run's binaries,
// and starts the hub. Stop removes it.
func StartHub(ctx context.Context, root string) (*Hub, error) {
	runs := filepath.Join(root, "lab", ".run")
	if err := os.MkdirAll(runs, 0o755); err != nil {
		return nil, err
	}
	name := "thinkpol-labhub-" + strings.ToLower(rand.Text()[:8])
	h := &Hub{Name: name, root: root, tmp: filepath.Join(runs, name)}
	if err := h.start(ctx); err != nil {
		return nil, errors.Join(err, h.Stop())
	}
	return h, nil
}

func (h *Hub) start(ctx context.Context) error {
	var err error
	if h.Arch, err = dockerArch(ctx); err != nil {
		return err
	}
	if h.Image, err = buildImage(ctx, h.root, "linux/"+h.Arch); err != nil {
		return err
	}
	bin := filepath.Join(h.tmp, "bin")
	for _, dir := range []string{h.tmp, bin, h.WorkDir()} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			return err
		}
	}
	if err := buildTools(ctx, h.root, h.Arch, bin); err != nil {
		return err
	}
	_, err = run(ctx, nil, "docker", "run", "-d", "--rm", "--init", "--name", h.Name, "--label", labelRoot+"="+h.root,
		"--network", "none",
		// SYS_ADMIN and no AppArmor profile: namespaces and their mounts.
		// The seccomp profile is Docker's plus pivot_root (lab/seccompgen).
		"--cap-add", "NET_ADMIN", "--cap-add", "SYS_ADMIN", "--security-opt", "apparmor=unconfined",
		"--security-opt", "seccomp="+filepath.Join(h.root, "lab", "seccomp.json"),
		"--device", "/dev/net/tun", "--tmpfs", "/lab:exec", "--tmpfs", "/tmp:exec",
		// Where ip netns has its names: not on the root the nodes copy.
		"--tmpfs", "/run",
		"-v", bin+":"+BinDir+":ro", "-v", h.root+":"+SrcDir+":ro", "-v", h.root+":"+h.root+":ro", "-v", h.WorkDir()+":"+h.WorkDir(),
		"-e", mountsEnv+"="+strings.Join([]string{BinDir, SrcDir, h.root, h.WorkDir()}, ":"),
		"-e", "PATH="+nodePath, "-e", "THINKPOL_LAB=1",
		// An end of its own, for a hub whose runner was killed.
		h.Image, "sleep", "3h")
	if err != nil {
		return err
	}
	_, err = run(ctx, nil, "docker", "exec", h.Name, "sh", "-ec", hubSetup)
	return err
}

// WorkDir is a directory of the run's at the same path in the hub and its
// nodes: go test's, whose test binaries run there.
func (h *Hub) WorkDir() string { return filepath.Join(h.tmp, "work") }

// Env is the environment of a lab test on the host.
func (h *Hub) Env() []string {
	return []string{"THINKPOL_LAB=1", HubEnv + "=" + h.Name, hubImageEnv + "=" + h.Image}
}

// Stop removes the hub, and with it every node.
func (h *Hub) Stop() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err := run(ctx, nil, "docker", "kill", h.Name) // --rm does the rest
	rmErr := os.RemoveAll(h.tmp)
	// Docker on a Mac lets go of a shared folder a moment after its container is gone.
	for range 20 {
		if rmErr == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
		rmErr = os.RemoveAll(h.tmp)
	}
	return errors.Join(err, rmErr)
}

// Down removes every hub of the checkout at root, and what runs left there.
func Down(ctx context.Context, root string) error {
	res, err := run(ctx, nil, "docker", "ps", "-aq", "--filter", "label="+labelRoot+"="+root)
	if err != nil {
		return err
	}
	if ids := strings.Fields(res.Stdout); len(ids) > 0 {
		if _, err := run(ctx, nil, "docker", append([]string{"rm", "-f"}, ids...)...); err != nil {
			return err
		}
	}
	return os.RemoveAll(filepath.Join(root, "lab", ".run"))
}

// hubSetup makes the hub ready for nodes. A cgroup that gives its children
// controllers holds no process itself, so the hub's own go to a child; a
// systemd node wants the controllers for its units. Docker mounts
// /proc/sys read-only: net's, which is per network namespace, is opened for
// the labs' switches.
const hubSetup = `
mount -o remount,rw /sys/fs/cgroup
mkdir /sys/fs/cgroup/hub /sys/fs/cgroup/lab
for p in $(cat /sys/fs/cgroup/cgroup.procs); do echo "$p" > /sys/fs/cgroup/hub/cgroup.procs 2>/dev/null || :; done
echo '+cpu +memory +pids' > /sys/fs/cgroup/cgroup.subtree_control
echo '+cpu +memory +pids' > /sys/fs/cgroup/lab/cgroup.subtree_control
mount --bind /proc/sys/net /proc/sys/net
mount -o remount,bind,rw /proc/sys/net
`

const nodePath = BinDir + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// inHub is the command that runs args in the hub: args themselves when this
// process is in it, as the lab's tests are but for those on the host.
func inHub(args ...string) []string {
	if hub := os.Getenv(HubEnv); hub != "" {
		return append([]string{"docker", "exec", "-i", hub}, args...)
	}
	return args
}

// hubScript runs a shell script in the hub; its error has the commands run.
func hubScript(ctx context.Context, script string) (Result, error) {
	cmd := inHub("sh", "-ex")
	return run(ctx, strings.NewReader(script), cmd[0], cmd[1:]...)
}

// Root finds the checkout: the nearest directory at or above the working
// one with a go.mod.
func Root() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("lab: not in the checkout: no go.mod at or above the working directory")
		}
		dir = parent
	}
}

func dockerArch(ctx context.Context) (string, error) {
	res, err := run(ctx, nil, "docker", "version", "--format", "{{.Server.Arch}}")
	if err != nil {
		return "", fmt.Errorf("lab: is Docker running? %w", err)
	}
	return strings.TrimSpace(res.Stdout), nil
}

// buildImage tags the image with a hash of the Dockerfile and the platform,
// so checkouts with the same Dockerfile share it.
func buildImage(ctx context.Context, root, platform string) (string, error) {
	dockerfile, err := os.ReadFile(filepath.Join(root, "lab", "Dockerfile"))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append(dockerfile, platform...))
	ref := fmt.Sprintf("thinkpol-lab:%x", sum[:6])
	if _, err := run(ctx, nil, "docker", "image", "inspect", "--format", "{{.Id}}", ref); err == nil {
		return ref, nil
	}
	// The Dockerfile comes on stdin: no build context, nothing from the
	// checkout ends up in the image.
	if _, err := run(ctx, bytes.NewReader(dockerfile), "docker", "build", "-q", "--platform", platform, "-t", ref, "-"); err != nil {
		return "", fmt.Errorf("lab: build image: %w", err)
	}
	return ref, nil
}

// buildTools builds what the nodes run into dir. thinkpol runs WireGuard's
// timers and the quiet time of a link sped up by WGTimerScale, so the lab sees
// rekeys and suspended links without waiting them out in real time.
func buildTools(ctx context.Context, root, arch, dir string) error {
	scale, err := WGTimerScale()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "thinkpol-lab-wgtimers-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	modfile, err := wgTimerModFile(ctx, root, tmp, scale)
	if err != nil {
		return err
	}
	overlay, err := quietTimeOverlay(root, tmp, scale)
	if err != nil {
		return err
	}
	version := "-ldflags=-X main.version=" + ThinkpolVersion
	thinkpol := []string{"build", version, "-overlay", overlay, "-o", filepath.Join(dir, "thinkpol")}
	if modfile != "" {
		thinkpol = append(thinkpol, "-modfile", modfile)
	}
	var builds sync.WaitGroup
	var failed [6]error
	for i, args := range [len(failed)][]string{
		append(thinkpol, "./cmd/thinkpol"),
		{"build", version, "-o", filepath.Join(dir, "real", "thinkpol"), "./cmd/thinkpol"},
		{"build", "-o", dir, "./lab/labctl", "./lab/labdns", "./lab/labmeet"},
		// Transports' programs: one that works, one that doesn't, and one that refuses to
		// have its links suspended.
		{"build", "-o", dir, "./examples/transport-go", "./internal/dataplane/transport/program/testdata/bad", "./lab/labplugin"},
		// What makes the maps.
		{"build", "-o", dir, "-modfile", "lab/tools/go.mod", "github.com/KucherenkoIvan/thinkpol-admin/cmd/tpol-admin"},
		// What TestShapingCapture sends with.
		{"test", "-c", "-o", filepath.Join(dir, "udp.test"), "./internal/dataplane/transport/udp"},
	} {
		cmd := append([]string{"GOOS=linux", "GOARCH=" + arch, "CGO_ENABLED=0", "go", "-C", root, args[0], "-trimpath", "-buildvcs=false"}, args[1:]...)
		builds.Go(func() { _, failed[i] = run(ctx, nil, "env", cmd...) })
	}
	builds.Wait()
	if err := errors.Join(failed[:]...); err != nil {
		return fmt.Errorf("lab: %w", err)
	}
	// What tpol-admin sets a machine up with, where it looks for it.
	return os.Link(filepath.Join(dir, "thinkpol"), filepath.Join(dir, "thinkpol-linux-"+arch))
}

// ThinkpolVersion is what the lab's thinkpol build says it is (`thinkpol
// version`, the status's agent_version): a test makes another version of
// it by replacing these bytes in a copy with as many others.
const ThinkpolVersion = "lab-build-1"

// Result is a finished command's output.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// outputGrace is how long a finished command's output is waited for when a
// process it left behind (nginx in the background) still holds it open.
const outputGrace = 2 * time.Second

// run runs a command. A non-zero exit is an error that carries the
// command's stderr; the Result is filled in either way.
func run(ctx context.Context, stdin io.Reader, name string, args ...string) (Result, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &stdout, &stderr
	cmd.WaitDelay = outputGrace
	err := cmd.Run()
	res := Result{Stdout: stdout.String(), Stderr: stderr.String()}
	var exit *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil:
		return res, nil
	case errors.As(err, &exit):
		res.ExitCode = exit.ExitCode()
		return res, fmt.Errorf("%s: exit %d: %s", describe(name, args), res.ExitCode, strings.TrimSpace(res.Stderr))
	default:
		return res, fmt.Errorf("%s: %w", describe(name, args), err)
	}
}

func describe(name string, args []string) string {
	s := name + " " + strings.Join(args, " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
