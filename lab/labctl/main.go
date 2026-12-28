// Command labctl runs lab tests: make lab-test, lab-gotest, lab-perf and
// lab-down on the host, and itself in the hub.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

const usage = `labctl <command>

  test [-v] [-run re] [-skip re] [-count n] [-timeout d] [pkgs...]
        run packages' tests in a hub of their own: ./lab's in the hub itself,
        where they start labs, any other's in a node (default: ./lab and every
        package with code of Linux's own or a test that needs a node)
  down  remove what this checkout's runs left`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	code, err := run(ctx, os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "labctl:", err)
		code = max(code, 1)
	}
	os.Exit(code)
}

func run(ctx context.Context, args []string) (int, error) {
	if len(args) == 0 {
		args = []string{""}
	}
	switch args[0] {
	case "test":
		return test(ctx, args[1:])
	case "down":
		root, err := lab.Root()
		if err != nil {
			return 1, err
		}
		return 0, lab.Down(ctx, root)
	case "exec": // go test -exec, for a test binary built for the hub
		return execInHub(ctx, args[1], args[2:])
	case "node": // in the hub: a command in a node of its own
		return lab.RunInNode(ctx, args[1], args[2:]...)
	case "netns": // in a node: whether container mode takes this for the host's network namespace
		_, err := fmt.Println(supervisor.InInitialNetns())
		return 0, err
	}
	return 2, fmt.Errorf("usage: %s", usage)
}

func test(ctx context.Context, args []string) (code int, err error) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	verbose := fs.Bool("v", false, "go test's")
	match := fs.String("run", "", "go test's")
	skip := fs.String("skip", "", "go test's")
	count := fs.Int("count", 1, "go test's")
	timeout := fs.Duration("timeout", 30*time.Minute, "go test's")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	root, err := lab.Root()
	if err != nil {
		return 1, err
	}
	pkgs := fs.Args()
	if len(pkgs) == 0 {
		if pkgs, err = labPackages(ctx, root); err != nil {
			return 1, err
		}
	}
	self, err := os.Executable()
	if err != nil {
		return 1, err
	}
	start := time.Now()
	hub, err := lab.StartHub(ctx, root)
	if err != nil {
		return 1, err
	}
	defer func() {
		if os.Getenv(lab.KeepEnv) == "" || code == 0 {
			err = errors.Join(err, hub.Stop())
		}
		fmt.Printf("lab: %s\n", time.Since(start).Round(time.Second))
	}()

	// -w: some thirty test binaries link faster without debuggers' data.
	flags := []string{"test", "-tags=lab", "-vet=off", "-ldflags=-w", fmt.Sprint("-count=", *count), fmt.Sprint("-timeout=", *timeout), fmt.Sprint("-v=", *verbose)}
	env := append(os.Environ(), "GOOS=linux", "GOARCH="+hub.Arch, "CGO_ENABLED=0", "GOTMPDIR="+hub.WorkDir())
	inHub := func(out io.Writer, match, skip string, parallel int, pkgs ...string) error {
		cmd := command(ctx, root, append(append(flags, "-run="+match, "-skip="+skip, "-p=8", fmt.Sprint("-parallel=", parallel), "-exec="+self+" exec "+hub.Name), pkgs...)...)
		cmd.Env = env
		cmd.Stdout, cmd.Stderr = out, out
		return cmd.Run()
	}
	var beside sync.WaitGroup
	var said, hostOut, longOut bytes.Buffer
	var hostErr, longErr error
	restSkip := *skip
	if len(fs.Args()) == 0 && *match == "" {
		restSkip = strings.Trim(*skip+"|"+longTests, "|")
		beside.Go(func() { longErr = inHub(&longOut, longTests, *skip, 64, "./lab") })
	}
	beside.Go(func() { hostErr = testOnHost(ctx, hub, root, pkgs, *match, append(flags, "-skip="+*skip), &hostOut) })
	err = inHub(io.MultiWriter(os.Stdout, &said), *match, restSkip, 16, pkgs...)
	beside.Wait()
	_, _ = os.Stdout.Write(append(longOut.Bytes(), hostOut.Bytes()...))
	if err = errors.Join(err, longErr, hostErr); err != nil {
		return 1, err
	}
	if !ranATest.MatchString(said.String() + hostOut.String()) {
		return 1, errors.New("no test ran: does one match -run?")
	}
	return 0, nil
}

// testOnHost runs the tests that need a real container, on the host, where Docker is.
func testOnHost(ctx context.Context, hub *lab.Hub, root string, pkgs []string, match string, flags []string, out io.Writer) error {
	names, err := containerTests(ctx, root, pkgs, match)
	if err != nil || names == "" {
		return err
	}
	cmd := command(ctx, root, append(flags, "-run="+names, "./lab")...)
	cmd.Env = append(os.Environ(), hub.Env()...)
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}

// longTests are ./lab's that take longest and wait for most of it: over 100 s, or over 60 s
// in subtests, which go test starts after every other test. In a full run they all begin
// at once, beside the others.
const longTests = "^(TestAChainSwitchesUnderATransfer|TestAHomeComputerRelays|TestAMachineIsSetUpOverSSH|TestAMachineJoinsByALink|" +
	"TestANewMapSpreadsByItself|TestAP2PLink.*|TestAQuietDeviceHasNoLink|TestASaturatedCleanUplinkDoesNotRedial|" +
	"TestAServersLinkLeavesByTheEgressInterface|TestASpaceIsRestoredFromABackup|TestIdleLinksProbeWithinTheirRange|TestLinksStayUpAtProductionTimings|" +
	"TestMembersLeaveByTheEgressInterface|TestTwoHomeRelaysFindAThirdNode)$"

// ranATest matches go test's line for a package some of whose tests ran.
var ranATest = regexp.MustCompile(`(?m)^ok\s.*s$`)

// command is a go command in root that a signal ends as Ctrl-C would.
func command(ctx context.Context, root string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = root
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	return cmd
}

// labPackages are ./lab and the packages with files of Linux's own, whose
// tests make test skips on another system, or tests that skip without the lab.
func labPackages(ctx context.Context, root string) ([]string, error) {
	const files = `{{$p := .}}{{range .TestGoFiles}}{{$p.ImportPath}} {{$p.Dir}}/{{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}{{$p.ImportPath}} {{$p.Dir}}/{{.}}{{"\n"}}{{end}}{{if or .TestGoFiles .XTestGoFiles}}{{range .GoFiles}}{{$p.ImportPath}} {{$p.Dir}}/{{.}}{{"\n"}}{{end}}{{end}}`
	cmd := command(ctx, root, "list", "-f", files, "./...")
	cmd.Env = append(os.Environ(), "GOOS=linux")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	pkgs := []string{"./lab"}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		pkg, file, ok := strings.Cut(line, " ")
		if !ok || slices.Contains(pkgs, pkg) {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		linux := strings.HasSuffix(file, "_linux.go") || strings.HasSuffix(file, "_linux_test.go")
		if linux || bytes.Contains(src, []byte(`Getenv("THINKPOL_LAB")`)) {
			pkgs = append(pkgs, pkg)
		}
	}
	return pkgs, nil
}

// containerTests is the -run pattern of ./lab's TestContainer… tests that
// match, "" when there are none or ./lab isn't among pkgs.
func containerTests(ctx context.Context, root string, pkgs []string, match string) (string, error) {
	const prefix = "TestContainer"
	if !slices.ContainsFunc(pkgs, func(p string) bool { return filepath.Clean(p) == "lab" }) {
		return "", nil
	}
	if match == "" {
		return "^" + prefix, nil
	}
	match, _, _ = strings.Cut(match, "/")
	out, err := command(ctx, root, "test", "-tags=lab", "-vet=off", "-list="+match, "./lab").Output()
	if err != nil {
		return "", fmt.Errorf("go test -list: %w", err)
	}
	var names []string
	for _, name := range strings.Fields(string(out)) {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "", nil
	}
	return "^(" + strings.Join(names, "|") + ")$", nil
}

// execInHub runs a test binary in the hub, in the working directory go test
// gave it: itself for ./lab's, in a node for any other package's.
func execInHub(ctx context.Context, hub string, args []string) (int, error) {
	dir, err := os.Getwd()
	if err != nil {
		return 1, err
	}
	root, err := lab.Root()
	if err != nil {
		return 1, err
	}
	docker := []string{"exec", "-w", dir}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "THINKPOL_LAB_") {
			docker = append(docker, "-e", name)
		}
	}
	docker = append(docker, hub)
	if dir != filepath.Join(root, "lab") {
		docker = append(docker, "labctl", "node", dir)
	}
	cmd := exec.CommandContext(ctx, "docker", append(docker, args...)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err = cmd.Run()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		return max(exit.ExitCode(), 1), nil
	}
	return 0, err
}
