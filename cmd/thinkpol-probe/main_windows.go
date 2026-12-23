// Command thinkpol-probe asks one Windows machine the questions thinkpol's design
// there rests on (docs/design/windows.md), and leaves the answers in a text file.
// It is thrown away once they are in.
//
// Each check runs in a process of its own, from an administrators' directory: one
// that fails, panics or hangs costs its own answers only, and the firewall drops
// that process's dynamic filters the moment it ends. What can outlive a process is
// harmless where it is (filters that name this program alone, services nothing
// starts, a DNS rule for a name nobody uses), and cleanup removes it.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"time"

	"golang.org/x/sys/windows"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

const (
	probeName  = "thinkpol-probe"
	exeName    = probeName + ".exe"
	reportName = probeName + "-report.txt"
)

type check struct {
	name, about string
	limit       time.Duration
	run         func(*report)
}

var checks = []check{
	{"machine", "What this Windows is", 2 * time.Minute, checkMachine},
	{"list", "What is in its firewall already", time.Minute, checkFirewallContents},
	{"sessions", "Firewall filters and the program that made them", time.Minute, checkSessions},
	{"filters", "What one filter can say", time.Minute, checkFilters},
	{"live", "Connections already open when the firewall changes", 3 * time.Minute, checkLiveFlows},
	{"dns", "Name lookups", 2 * time.Minute, checkDNS},
	{"restart", "A service that keeps dying", time.Minute, checkServiceRestarts},
	{"stop", "A service whose dependency is stopped", time.Minute, checkDependencyStop},
	{"pipe", "The local API's pipe, served from this terminal", time.Minute, checkPipe},
	{"pipe-system", "The local API's pipe, served by a service", 2 * time.Minute, checkPipeAsSystem},
	{"files", "Files and folders", time.Minute, checkFiles},
}

func main() {
	args := append(os.Args[1:], "", "")
	var err error
	switch args[0] {
	case "":
		err = asAdministrator(run)
	case "mark":
		err = asAdministrator(mark)
	case "after":
		err = asAdministrator(after)
	case "cleanup":
		if err = asAdministrator(func(context.Context) error { return cleanUp() }); err == nil {
			fmt.Println("Nothing of the probe is left but its own file and the report.")
		}
	// The rest the probe runs itself.
	case "check":
		dieWithParent()
		runCheck(args[1], &report{os.Stdout})
	case "hold":
		err = hold()
	case "echo":
		_, err = io.Copy(os.Stdout, os.Stdin)
	case "boot":
		var s string
		s, err = trusteddir.BootSession()
		fmt.Print(s)
	case "service":
		err = runService(args[1], args[2])
	default:
		err = errors.New("commands: none (the whole probe), mark, after, cleanup")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func asAdministrator(f func(context.Context) error) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("run this in a terminal opened with \"Run as administrator\"")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return f(ctx)
}

func runCheck(name string, r *report) {
	more := []check{{name: "pipe-user", run: checkPipeAsUser}, {name: "after", run: checkAfter}, {name: "mark", run: plantMark}}
	for _, c := range append(more, checks...) {
		if c.name == name {
			c.run(r)
		}
	}
}

// dieWithParent ends this process when the one that started it is gone: the pipe
// to its standard input closes.
func dieWithParent() {
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(3)
	}()
}

const intro = `This asks Windows about %d things and takes a few minutes. It blocks only its own
traffic: your other programs keep their network and their names.

Nothing it adds to the firewall outlives a restart, even if it crashes. What else a
crash can leave does nothing by itself (a folder, two services that never start on
their own, a DNS rule for a name nobody uses). To remove it all, at any time:

    %s cleanup

It sends nothing anywhere but a few test packets: to addresses reserved for
documentation, and lookups of example.com to a public DNS server (one of %v).

`

func run(ctx context.Context) error {
	fmt.Printf(intro, len(checks), exeName, publicServers)
	if err := cleanUp(); err != nil {
		fmt.Println("Left from an earlier run:", err)
	}
	path, err := reportPath()
	if err != nil {
		return err
	}
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	r := &report{out}
	r.printf("%s, %s, version %s\n\nKeep this file private: it names this machine's adapters, routes and firewall entries.\nEvery YES is what thinkpol's design hopes for; ? is a question left without an answer.\n", probeName, time.Now().Format(time.DateTime), version())
	exe, err := install(r)
	if err != nil {
		return errors.Join(err, cleanUp())
	}
	for i, c := range checks {
		if ctx.Err() != nil {
			r.printf("\nStopped by the user.\n")
			break
		}
		fmt.Printf("%2d of %d  %s\n", i+1, len(checks), c.about)
		r.printf("\n== %s\n", c.about)
		runChild(ctx, r, exe, c)
	}
	left := cleanUp()
	r.printf("\n== Cleanup\n")
	r.answer("Is everything the probe added gone again?", left == nil, "%s", text(left))
	fmt.Printf("\nDone. The report is\n\n    %s\n\nSend it back privately. Don't post it anywhere public.\n", path)
	return left
}

// runChild runs a check in a process of its own and copies its answers.
func runChild(ctx context.Context, r *report, exe string, c check) {
	ctx, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	err := child(ctx, r.w, exe, "check", c.name)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("it took more than %v and was ended", c.limit)
	}
	if err != nil {
		r.unknown("What is missing above", err)
	}
	if err := removeFirewall(); err != nil { // what an ended check left would answer the next one's questions
		r.unknown("Are this check's filters gone?", err)
	}
}

func child(ctx context.Context, w io.Writer, exe string, args ...string) error {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.WaitDelay = 5 * time.Second
	var errOut tail
	cmd.Stdout, cmd.Stderr = w, &errOut
	if _, err := cmd.StdinPipe(); err != nil { // dieWithParent reads it
		return err
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w %s", err, errOut)
	}
	return nil
}

// tail keeps the start of what a crash prints: the panic, not its goroutines.
type tail []byte

func (t *tail) Write(p []byte) (int, error) {
	*t = append(*t, p[:min(len(p), 400-min(len(*t), 400))]...)
	return len(p), nil
}

// install copies the probe where only administrators can write: a service runs it as
// SYSTEM, and the firewall knows it by its path.
func install(r *report) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(self)
	if err != nil {
		return "", err
	}
	dir, err := trusteddir.Make(programDir())
	if err == nil {
		err = trusteddir.WriteFile(dir, exeName, data)
		_ = dir.Close()
	}
	r.printf("\n== Where thinkpol will live\n")
	r.answer("Does thinkpol trust a folder of its own under Program Files?", err == nil, "%s", text(err))
	path := filepath.Join(programDir(), exeName)
	if err == nil {
		return path, nil
	}
	if err := os.MkdirAll(programDir(), 0o700); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, data, 0o700)
}

func reportPath() (string, error) {
	self, err := os.Executable()
	return filepath.Join(filepath.Dir(self), reportName), err
}

func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	v := ""
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" || s.Key == "vcs.modified" && s.Value == "true" {
			v += s.Key[len("vcs."):] + " " + s.Value + " "
		}
	}
	return v
}
