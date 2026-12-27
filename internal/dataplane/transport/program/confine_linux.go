//go:build linux && !android

package program

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// What a program may take of the machine: one that grows is refused memory, or is the
// first the kernel kills.
const (
	maxMemory  = 512 << 20
	maxThreads = 256
	niceness   = 5
)

// ConfinedCommand is the thinkpol command that calls RunConfined.
const ConfinedCommand = "run-program"

// Supported is an error where a program can't be confined.
func Supported() error { return nil }

// checkFile wants a file that only root can change, in directories only root can.
func (p *Program) checkFile() error {
	if p.UID == 0 {
		return nil
	}
	dir, err := trusteddir.Open(filepath.Dir(p.Path))
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	var st unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), filepath.Base(p.Path), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return &os.PathError{Op: "stat", Path: p.Path, Err: err}
	}
	switch {
	case st.Mode&unix.S_IFMT != unix.S_IFREG:
		return fmt.Errorf("%s: not a regular file (a symlink is refused)", p.Path)
	case st.Uid != 0:
		return fmt.Errorf("%s: owned by uid %d, not by root; chown it to root", p.Path, st.Uid)
	case st.Mode&0o022 != 0:
		return fmt.Errorf("%s: mode %04o lets others than root change it; chmod 755 it", p.Path, st.Mode&0o7777)
	}
	if _, err := unix.Lgetxattr(p.Path, "security.capability", nil); err == nil {
		// The kernel would run it without the signal that ends it with thinkpol.
		return fmt.Errorf("%s: has capabilities of its own; setcap -r it", p.Path)
	}
	return nil
}

func (p *Program) command() *exec.Cmd {
	if p.UID == 0 {
		return exec.Command(p.Path)
	}
	cmd := exec.Command("/proc/self/exe", ConfinedCommand, p.Path)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: p.UID, Gid: p.UID, Groups: []uint32{}},
		Setsid:     true,
		Pdeathsig:  syscall.SIGKILL,
	}
	if ownNamespace() {
		cmd.SysProcAttr.Cloneflags = unix.CLONE_NEWPID
	}
	return cmd
}

// ownNamespace says whether a program is the first of a PID namespace of its own: then
// the kernel kills whatever it started with it, before anyone hears of its end. In a
// container, which may not make one, killUser and the container's end do that.
func ownNamespace() bool {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	return unix.Capget(&hdr, &caps[0]) == nil && caps[0].Effective&(1<<unix.CAP_SYS_ADMIN) != 0
}

// RunConfined becomes the program at path, which runs with what this process has left:
// no way to more privileges, and bounded memory.
func RunConfined(path string) error {
	runtime.LockOSThread() // the thread that calls exec gives the program its own limits
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	if err := unix.Setpriority(unix.PRIO_PROCESS, 0, niceness); err != nil {
		return fmt.Errorf("setpriority: %w", err)
	}
	if err := os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0); err != nil {
		return err
	}
	// The signal that ends this process with thinkpol doesn't come if thinkpol was
	// killed before it was asked for. Standard input has ended then.
	if n, _ := unix.Poll([]unix.PollFd{{Fd: 0}}, 0); n != 0 {
		return errors.New("thinkpol is gone")
	}
	env := os.Environ()
	for what, max := range map[int]uint64{unix.RLIMIT_CORE: 0, unix.RLIMIT_NPROC: maxThreads, unix.RLIMIT_DATA: maxMemory} {
		if err := unix.Setrlimit(what, &unix.Rlimit{Cur: max, Max: max}); err != nil {
			return fmt.Errorf("rlimit %d: %w", what, err)
		}
	}
	return &os.PathError{Op: "run", Path: path, Err: unix.Exec(path, []string{path}, env)}
}

// as runs f with the program's group and user as the ones files are opened with.
func (p *Program) as(user uint32, f func() error) error {
	if p.UID == 0 {
		return f()
	}
	done := make(chan error)
	go func() {
		runtime.LockOSThread() // for good: the thread ends with this goroutine
		done <- func() error {
			_, _ = unix.SetfsgidRetGid(int(p.UID))
			_, _ = unix.SetfsuidRetUid(int(user))
			gid, _ := unix.SetfsgidRetGid(-1) // changes nothing, says what holds
			uid, _ := unix.SetfsuidRetUid(-1)
			if gid != int(p.UID) || uid != int(user) {
				return fmt.Errorf("can't open files as user %d, group %d", user, p.UID)
			}
			return f()
		}()
	}()
	return <-done
}

// killUser ends every process of the program's user, where no PID namespace does. The
// first run finds what a thinkpol that was killed left. With a namespace it would only
// find others': a host sees its containers' processes, whose programs have the same users.
func (p *Program) killUser() error {
	if p.UID == 0 || ownNamespace() {
		return nil
	}
	for end := time.Now().Add(endWithin); ; {
		pids, err := processesOf(p.UID)
		if err != nil || len(pids) == 0 {
			return err
		}
		if time.Now().After(end) {
			return fmt.Errorf("processes %v of user %d don't end", pids, p.UID)
		}
		for _, pid := range pids {
			killIfOf(p.UID, pid)
		}
		time.Sleep(5 * time.Millisecond) // the kernel tells nobody but its parent that a process is gone
	}
}

func processesOf(uid uint32) ([]int, error) {
	dir, err := os.Open("/proc")
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, name := range names {
		if pid, err := strconv.Atoi(name); err == nil && isOf(uid, pid) {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// killIfOf holds the process while it looks whose it is, so that its number can't have
// become another's.
func killIfOf(uid uint32, pid int) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return
	}
	defer func() { _ = unix.Close(fd) }()
	if isOf(uid, pid) {
		_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
	}
}

// isOf is false for a zombie: it runs no more.
func isOf(uid uint32, pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return false
	}
	lines := strings.Split(string(b), "\n")
	is := func(key, value string) bool {
		return slices.ContainsFunc(lines, func(l string) bool {
			f := strings.Fields(l)
			return len(f) > 1 && f[0] == key && f[1] == value
		})
	}
	return is("Uid:", strconv.FormatUint(uint64(uid), 10)) && !is("State:", "Z")
}
