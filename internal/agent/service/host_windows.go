package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

const hostRoot = ""

func runtimeDirs() []string { return []string{filepath.Join(agent.DefaultDataDir, "run")} }

func hostSystem() System { return hostSCM() }

func hostSCM() SCM {
	return SCM{
		Query: queryService, WaitExit: waitExit, GroupSID: groupSID, Members: winhost.GroupMembers, Account: accountName,
		Poll: 100 * time.Millisecond,
	}
}

// Allow is SCM's, on this machine.
func Allow(ctx context.Context, user string) error { return hostSCM().Allow(ctx, runTool, user) }

func accountName(sid string) (string, error) {
	u, err := user.LookupId(sid)
	if err != nil {
		return "", err
	}
	return shortName(u), nil
}

// shortName leaves this machine's own name out, as net.exe does.
func shortName(u *user.User) string {
	host, name, _ := strings.Cut(u.Username, `\`)
	if here, err := windows.ComputerName(); err == nil && strings.EqualFold(host, here) {
		return name
	}
	return u.Username
}

// HostService is what Windows has of the service, for diag.
func HostService() []string { return SCM{Query: queryService}.inspect() }

func queryService() (SCMService, error) {
	m, err := mgr.Connect()
	if err != nil {
		return SCMService{}, fmt.Errorf("opening the service manager: %w", err)
	}
	defer func() { _ = m.Disconnect() }()
	s, err := m.OpenService(ServiceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return SCMService{}, fs.ErrNotExist
	}
	if err != nil {
		return SCMService{}, fmt.Errorf("opening the service %s: %w", ServiceName, err)
	}
	defer func() { _ = s.Close() }()
	c, cerr := s.Config()
	actions, aerr := s.RecoveryActions()
	reset, rerr := s.ResetPeriod()
	st, serr := s.Query()
	if err := errors.Join(cerr, aerr, rerr, serr); err != nil {
		return SCMService{}, fmt.Errorf("reading the service %s: %w", ServiceName, err)
	}
	out := SCMService{
		Command: c.BinaryPathName, Account: c.ServiceStartName, Type: c.ServiceType, Start: c.StartType, DependsOn: c.Dependencies,
		ResetSeconds: reset, State: uint32(st.State), Process: st.ProcessId,
	}
	for _, a := range actions {
		out.Recovery = append(out.Recovery, SCMAction{uint32(a.Type), a.Delay})
	}
	return out, nil
}

// waitExit returns at once for a process that is gone.
func waitExit(pid uint32, limit time.Duration) {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return
	}
	defer func() { _ = windows.CloseHandle(h) }()
	_, _ = windows.WaitForSingleObject(h, uint32(limit.Milliseconds()))
}

// runBinary runs a thinkpol binary with a console of its own: neither a Ctrl-C at
// the update's nor closing that window reaches an install halfway through its stop
// and start. The child inherits lock.
func runBinary(ctx context.Context, lock *os.File, path string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if lock != nil {
		h := windows.Handle(lock.Fd())
		if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return "", err
		}
		cmd.SysProcAttr.AdditionalInheritedHandles = []syscall.Handle{syscall.Handle(h)}
	}
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w: %s", path, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// InstallingUser is whoever runs the install: an administrator who answered another
// user's prompt is themselves here, and names that user with -user.
func InstallingUser() string {
	u, err := user.Current()
	if err != nil || u.Uid == "S-1-5-18" { // SYSTEM
		return ""
	}
	return shortName(u)
}

// runTool never looks a tool up in %PATH%: install runs as an administrator.
func runTool(ctx context.Context, tool string, args ...string) (string, error) {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(dir, tool), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	b, err := cmd.CombinedOutput()
	out := fromOEM(b)
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", tool, strings.Join(args, " "), err, strings.TrimSpace(out))
	}
	return out, nil
}

// fromOEM decodes what a console tool writes to a pipe: the machine's language in
// its old code page.
func fromOEM(b []byte) string {
	const oem = 1 // CP_OEMCP
	if len(b) == 0 {
		return ""
	}
	n, err := windows.MultiByteToWideChar(oem, 0, &b[0], int32(len(b)), nil, 0)
	if err != nil {
		return string(b)
	}
	wide := make([]uint16, n)
	if _, err := windows.MultiByteToWideChar(oem, 0, &b[0], int32(len(b)), &wide[0], n); err != nil {
		return string(b)
	}
	return windows.UTF16ToString(wide)
}
