package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"
)

// SCM is Windows' service manager: changed through sc.exe, read through its API,
// because sc.exe answers in the machine's language.
type SCM struct {
	// Query's error is fs.ErrNotExist without the service.
	Query func() (SCMService, error)
	// WaitExit returns once the process is gone, or after limit.
	WaitExit func(pid uint32, limit time.Duration)
	// GroupSID is a local group's.
	GroupSID func(name string) (string, error)
	// Members are the SIDs of who is in a local group now.
	Members func(group string) ([]string, error)
	// Account is a user's name, as net.exe takes it.
	Account func(sid string) (string, error)
	// Poll is how often a stop looks: Windows' notification of a state change
	// wants a thread that sleeps for it.
	Poll time.Duration
}

const ServiceName = "thinkpol"

// SCMService is what the manager has of the service, in Windows' numbers.
type SCMService struct {
	Command, Account string
	Type, Start      uint32
	DependsOn        []string
	Recovery         []SCMAction
	ResetSeconds     uint32

	State, Process uint32
}

type SCMAction struct {
	Type  uint32
	Delay time.Duration
}

const (
	scmOwnProcess = 0x10
	scmAutomatic  = 2
	scmRestart    = 1

	scmStopped = 1
	scmRunning = 4
)

// The exit codes of sc.exe are Windows' error numbers.
const (
	errCannotAcceptControl = 1061 // it is starting or stopping
	errAlreadyRunning      = 1056
	errNotActive           = 1062
)

// serviceRights are Windows' default ones without CR, the right to send a control of
// a service's own, for whoever isn't SYSTEM or an administrator: with it any user
// could stop the agent for good (controlStopForGood).
//
// The group and each of its members may also start the service, never stop it: a quit
// goes through the agent, which leaves nothing on the host. The members are named
// because their tokens have the group only from the next time they sign in.
const serviceRights = "D:(A;;CCLCSWRPWPDTLOCRRC;;;SY)(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;BA)(A;;CCLCSWLORC;;;IU)(A;;CCLCSWLORC;;;SU)"

func (s SCM) setRights(ctx context.Context, run Runner, groupSID string) error {
	members, err := s.Members(Group)
	if err != nil {
		return err
	}
	rights := serviceRights
	for _, sid := range append([]string{groupSID}, members...) {
		rights += "(A;;CCLCSWRPLORC;;;" + sid + ")"
	}
	_, err = run(ctx, "sc.exe", "sdset", ServiceName, rights)
	return err
}

func (s SCM) refreshRights(ctx context.Context, run Runner) error {
	id, err := s.GroupSID(Group)
	if err != nil {
		return err
	}
	return s.setRights(ctx, run, id)
}

// Allow lets one more user use the service, which goes on meanwhile.
func (s SCM) Allow(ctx context.Context, run Runner, user string) error {
	if _, err := s.Query(); errors.Is(err, fs.ErrNotExist) {
		return ErrNotInstalled
	}
	id, err := s.EnsureGroup(ctx, run, Group)
	if err != nil {
		return err
	}
	if err := s.AddToGroup(ctx, run, user, Group); err != nil {
		return err
	}
	return s.setRights(ctx, run, id)
}

func scmService(d Definition) SCMService {
	return SCMService{
		// Unquoted, a path with a space also names C:\Program.exe, which Windows
		// would try first.
		Command: `"` + d.Binary + `" up -service`, Account: "LocalSystem", Type: scmOwnProcess, Start: scmAutomatic,
		// BFE is the firewall's engine.
		DependsOn: []string{"BFE", "Nsi", "Tcpip"},
		// The last action repeats, without a limit.
		Recovery: []SCMAction{{scmRestart, RestartAfterSeconds * time.Second}}, ResetSeconds: 86400,
	}
}

func (s SCMService) definition() []byte {
	return fmt.Appendf(nil, "command %s\naccount %s\ntype %#x\nstart %d\ndepends on %s\non failure %v, counted anew after %d s\n",
		s.Command, s.Account, s.Type, s.Start, strings.Join(s.DependsOn, "/"), s.Recovery, s.ResetSeconds)
}

func (SCM) Present(string) error { return nil }

func (SCM) DefinitionPath() string { return "Windows service " + ServiceName }

// Render says nothing of the crash trace: the agent opens it itself.
func (SCM) Render(d Definition) []byte { return scmService(d).definition() }

func (s SCM) Installed(string) ([]byte, error) {
	st, err := s.Query()
	if err != nil {
		return nil, err
	}
	return st.definition(), nil
}

func (s SCM) Define(ctx context.Context, run Runner, _ string, d Definition) error {
	verb := "config"
	if _, err := s.Query(); errors.Is(err, fs.ErrNotExist) {
		verb = "create"
	}
	want := scmService(d)
	if _, err := run(ctx, "sc.exe", verb, ServiceName, "binPath=", want.Command, "type=", "own", "start=", "auto",
		"depend=", strings.Join(want.DependsOn, "/"), "obj=", want.Account); err != nil {
		return err
	}
	if err := s.setRights(ctx, run, d.GroupID); err != nil {
		return err
	}
	_, err := run(ctx, "sc.exe", "failure", ServiceName, "reset=", fmt.Sprint(want.ResetSeconds),
		"actions=", fmt.Sprintf("restart/%d", want.Recovery[0].Delay.Milliseconds()))
	return err
}

// Start: Windows may have restarted a crashed agent just before.
func (SCM) Start(ctx context.Context, run Runner) error {
	_, err := run(ctx, "sc.exe", "start", ServiceName)
	return unlessExit(err, errAlreadyRunning)
}

// Stop asks for a stop the agent doesn't come back from (controlStopForGood), and
// waits for its process too, which still holds its files once the service is
// stopped.
func (s SCM) Stop(ctx context.Context, run Runner) error {
	const wait = (StopTimeoutSeconds + 15) * time.Second
	deadline := time.Now().Add(wait)
	for process := uint32(0); ; {
		st, err := s.Query()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if st.State == scmStopped {
			if process != 0 {
				s.WaitExit(process, 10*time.Second)
			}
			return nil
		}
		process = st.Process
		if st.State == scmRunning {
			_, err := run(ctx, "sc.exe", "control", ServiceName, fmt.Sprint(controlStopForGood))
			if err := unlessExit(err, errCannotAcceptControl, errNotActive); err != nil {
				return err
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the service still runs %v after it was asked to stop (process %d)", wait, process)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.Poll):
		}
	}
}

// Remove disables the service first, so a restart Windows has pending after a crash
// fails.
func (s SCM) Remove(ctx context.Context, run Runner) error {
	if _, err := s.Query(); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if _, err := run(ctx, "sc.exe", "config", ServiceName, "start=", "disabled"); err != nil {
		return err
	}
	return s.Stop(ctx, run)
}

func (s SCM) State(context.Context, Runner) string {
	st, err := s.Query()
	if errors.Is(err, fs.ErrNotExist) {
		return "Windows has no service " + ServiceName
	}
	if err != nil {
		return fmt.Sprintf("Windows couldn't be asked about the service (%v)", err)
	}
	state := "neither stopped nor running"
	switch st.State {
	case scmStopped:
		state = "stopped"
	case scmRunning:
		state = "running"
	}
	start := "it doesn't start with Windows"
	if st.Start == scmAutomatic {
		start = "it starts with Windows"
	}
	return fmt.Sprintf("Windows reports the service %s; %s", state, start)
}

func (s SCM) inspect() []string {
	lines := []string{s.State(context.Background(), nil)}
	if definition, err := s.Installed(""); err == nil {
		lines = append(lines, strings.Split(strings.TrimSpace(string(definition)), "\n")...)
	}
	return lines
}

func (SCM) Forget(ctx context.Context, run Runner, _ string) error {
	_, err := run(ctx, "sc.exe", "delete", ServiceName)
	return err
}

// EnsureGroup asks first: net.exe has one exit code for every failure.
func (s SCM) EnsureGroup(ctx context.Context, run Runner, group string) (string, error) {
	if _, err := run(ctx, "net.exe", "localgroup", group); err != nil {
		if _, err := run(ctx, "net.exe", "localgroup", group, "/add"); err != nil {
			return "", err
		}
	}
	return s.GroupSID(group)
}

// AddToGroup takes a name or a SID, which is the app's: its user's name may hold
// anything. It looks for the name on a line of its own, which no language changes.
func (s SCM) AddToGroup(ctx context.Context, run Runner, user, group string) error {
	if strings.HasPrefix(user, "S-1-") {
		name, err := s.Account(user)
		if err != nil {
			return err
		}
		user = name
	}
	_, err := run(ctx, "net.exe", "localgroup", group, user, "/add")
	if err == nil {
		return nil
	}
	if out, lerr := run(ctx, "net.exe", "localgroup", group); lerr == nil {
		for line := range strings.Lines(out) {
			if strings.EqualFold(strings.TrimSpace(line), user) {
				return nil
			}
		}
	}
	return err
}

func unlessExit(err error, codes ...int) error {
	var x interface {
		error
		ExitCode() int
	}
	if errors.As(err, &x) && slices.Contains(codes, x.ExitCode()) {
		return nil
	}
	return err
}
