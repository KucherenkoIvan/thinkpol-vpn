package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// The probe's two services start only when the probe starts them (or, for a few
// seconds, when Windows restarts one that died: that is what is asked). The second
// depends on the first, as thinkpol's does on the firewall's service.
const (
	mainService      = probeName
	dependentService = probeName + "-dependent"
)

const serviceLog = "service.log" // what a service did, one line each
const serviceOut = "service.out" // what a check run by a service answered

// makeService replaces what is left of an earlier one.
func makeService(m *mgr.Mgr, name string, dependsOn []string, args ...string) (*mgr.Service, error) {
	if err := removeService(name); err != nil {
		return nil, err
	}
	s, err := m.CreateService(name, filepath.Join(programDir(), exeName), mgr.Config{DisplayName: name, Dependencies: dependsOn, StartType: mgr.StartManual}, append([]string{"service"}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("making the service %s: %w", name, err)
	}
	return s, nil
}

func restartOnFailure(s *mgr.Service, delay time.Duration) error {
	return errors.Join(
		s.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: delay}}, 86400),
		s.SetRecoveryActionsOnNonCrashFailures(true))
}

func removeService(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer func() { _ = m.Disconnect() }()
	s, err := m.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return err
	}
	// Deleted before it is stopped, so nothing restarts it.
	err = unless(s.Delete(), windows.ERROR_SERVICE_MARKED_FOR_DELETE)
	_, stopErr := s.Control(svc.Stop)
	if errors.Is(stopErr, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) || errors.Is(stopErr, windows.ERROR_SERVICE_NOT_ACTIVE) {
		stopErr = nil
	}
	_ = s.Close() // Windows removes it when nobody holds it any more
	if err = errors.Join(err, stopErr); err != nil {
		return err
	}
	return waitFor(15*time.Second, "the service to go", func() (bool, error) {
		s, err := m.OpenService(name)
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return true, nil
		}
		if err == nil {
			_ = s.Close()
		}
		return false, unless(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE)
	})
}

func unless(err error, code windows.Errno) error {
	if errors.Is(err, code) {
		return nil
	}
	return err
}

// waitFor looks every 100 ms: the service manager has no event for what it waits for.
func waitFor(limit time.Duration, what string, done func() (bool, error)) error {
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if ok, err := done(); ok || err != nil {
			return err
		}
	}
	return fmt.Errorf("waited %v for %s", limit, what)
}

func logPath() string { return filepath.Join(programDir(), serviceLog) }

func logged() string {
	b, _ := os.ReadFile(logPath())
	return string(b)
}

// starts counts the services' starts since the log began.
func starts() int { return strings.Count(logged(), " started,") }

func logLine(format string, args ...any) error {
	f, err := os.OpenFile(logPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%s %s;\n", time.Now().Format("15:04:05.000"), fmt.Sprintf(format, args...))
	return errors.Join(err, f.Close())
}

// service is a mode of this program as a service: it runs until it returns, with
// the service's exit code, or until stop is closed.
type service func(stop <-chan struct{}) uint32

func (run service) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	stop, code := make(chan struct{}), make(chan uint32, 1)
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop}
	go func() { code <- run(stop) }()
	for {
		select {
		case c := <-code:
			return false, c
		case r := <-requests:
			if r.Cmd == svc.Interrogate {
				status <- r.CurrentStatus
			} else if r.CurrentStatus.State == svc.Running {
				status <- svc.Status{State: svc.StopPending}
				close(stop)
			}
		}
	}
}

func runService(mode, arg string) error {
	name, body := mainService, service(nil)
	switch mode {
	case "idle":
		body = idle
	case "dying":
		body = dying
	case "dependent":
		name, body = dependentService, dependent
	case "check":
		body = func(<-chan struct{}) uint32 { return checkAsService(arg) }
	default:
		return errors.New("the probe runs this itself")
	}
	return svc.Run(name, body)
}

func startLine() error {
	reason, err := svc.DynamicStartReason()
	why := fmt.Sprintf("reason %#x", uint32(reason))
	if err == nil && reason == svc.StartReasonRestartOnFailure {
		why = "by Windows after a failure"
	}
	return logLine("%s started, process %d, %s", os.Args[2], os.Getpid(), why)
}

func idle(stop <-chan struct{}) uint32 {
	if startLine() != nil {
		return 0
	}
	<-stop
	_ = logLine("idle asked to stop")
	return 0
}

const deaths = 4

// dying dies four times: twice without a word, twice by stopping with an error. It
// counts them in the log, so it stops for good whatever becomes of the probe.
func dying(<-chan struct{}) uint32 {
	if startLine() != nil {
		return 0
	}
	time.Sleep(300 * time.Millisecond) // Windows hears that it runs before it dies
	switch n := starts(); {
	case n > deaths:
		return 0
	case n > deaths/2:
		return 1
	default:
		os.Exit(1)
		return 1
	}
}

func checkServiceRestarts(r *report) {
	const question = "Does Windows go on restarting a service that keeps dying, with one restart action?"
	m, err := mgr.Connect()
	if err != nil {
		r.unknown(question, err)
		return
	}
	defer func() { _ = m.Disconnect() }()
	s, err := makeService(m, mainService, nil, "dying")
	if err == nil {
		_ = os.Remove(logPath())
		err = errors.Join(restartOnFailure(s, time.Second), s.Start())
		_ = s.Close()
	}
	if err != nil {
		r.unknown(question, err)
		return
	}
	err = waitFor(30*time.Second, "a fifth start", func() (bool, error) { return starts() > deaths, nil })
	r.answer(question, err == nil, "died without a word twice, then stopped with an error twice: %s %s", logged(), text(err))
	r.ask("Is the service removed?", true, removeService(mainService), "")
}

// dependent stops with an error the first time it is asked to stop, as thinkpol does
// at a stop nobody meant, and for good the second time.
func dependent(stop <-chan struct{}) uint32 {
	if startLine() != nil {
		return 0
	}
	<-stop
	first := !strings.Contains(logged(), "dependent asked")
	if logLine("dependent asked to stop, the service it needs is in state %s", stateOf(mainService)) != nil || !first {
		return 0
	}
	return 1
}

// stateOf is a service's state by the number Windows gives it: 1 stopped, 3 stopping,
// 4 running.
func stateOf(name string) string {
	all, err := services()
	if err != nil {
		return text(err)
	}
	return strconv.Itoa(int(all[name].CurrentState))
}

func checkDependencyStop(r *report) {
	const (
		order = "Is a service still running when those that need it are asked to stop?"
		back  = "Does Windows restart the one that stopped with an error, and what it needs?"
	)
	err := func() error {
		m, err := mgr.Connect()
		if err != nil {
			return err
		}
		defer func() { _ = m.Disconnect() }()
		needed, err := makeService(m, mainService, nil, "idle")
		if err != nil {
			return err
		}
		defer func() { _ = needed.Close() }()
		s, err := makeService(m, dependentService, []string{mainService}, "dependent")
		if err != nil {
			return err
		}
		defer func() { _ = s.Close() }()
		_ = os.Remove(logPath())
		// Long enough for net.exe to stop the other one first.
		if err := errors.Join(restartOnFailure(s, 10*time.Second), s.Start()); err != nil {
			return err
		}
		if err := waitFor(10*time.Second, "both to start", func() (bool, error) { return starts() == 2, nil }); err != nil {
			return err
		}
		// net.exe, as an administrator would stop the firewall's service with.
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, systemTool("net.exe"), "stop", mainService, "/y").Run()
	}()
	if err != nil {
		r.unknown(order, fmt.Errorf("%w; %s", err, logged()))
		r.unknown(back, err)
	} else {
		r.answer(order, strings.Contains(logged(), "in state 4"), "%s", logged())
		err = waitFor(30*time.Second, "both to start again", func() (bool, error) { return starts() == 4, nil })
		r.answer(back, err == nil, "%s %s", logged(), text(err))
	}
	r.ask("Are both services removed?", true, errors.Join(removeService(dependentService), removeService(mainService)), "")
}

// checkAsService is a check run as SYSTEM: its answers go to a file.
func checkAsService(name string) uint32 {
	f, err := os.Create(filepath.Join(programDir(), serviceOut))
	if err != nil {
		return 1
	}
	defer func() { _ = f.Close() }()
	time.AfterFunc(time.Minute, func() { os.Exit(1) }) // nobody ends a service that hangs
	runCheck(name, &report{f})
	return 0
}

// asSystem runs a check in a service and copies its answers.
func asSystem(r *report, name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer func() { _ = m.Disconnect() }()
	out := filepath.Join(programDir(), serviceOut)
	_ = os.Remove(out)
	s, err := makeService(m, mainService, nil, "check", name)
	if err != nil {
		return err
	}
	if err = s.Start(); err == nil {
		err = waitFor(40*time.Second, "the service to finish", func() (bool, error) {
			st, err := s.Query()
			if err == nil && st.State == svc.Stopped && st.Win32ExitCode != 0 { // a crash is 1067
				err = windows.Errno(st.Win32ExitCode)
			}
			return st.State == svc.Stopped, err
		})
	}
	_ = s.Close()
	answers, readErr := os.ReadFile(out)
	_, _ = r.w.Write(answers)
	return errors.Join(err, readErr, removeService(mainService))
}
