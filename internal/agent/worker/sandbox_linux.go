//go:build linux && !android

package worker

import (
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
)

// RunDir is the worker's own tmpfs, where netcfg keeps its lock files
// (netcfg.LockDir); nothing of the node's /run is visible.
const RunDir = "/run/thinkpol"

// deviceNodes are bind-mounted from the host, because mknod is not allowed in
// a user namespace.
var deviceNodes = []string{"/dev/null", "/dev/zero", "/dev/urandom", "/dev/net/tun"}

// netCaps are the capabilities a worker keeps, all confined to its own
// namespaces: NET_ADMIN for its TUN, routes and nftables, NET_RAW for the
// data plane, NET_BIND_SERVICE for its DNS resolver on port 53.
var netCaps = []uintptr{unix.CAP_NET_ADMIN, unix.CAP_NET_RAW, unix.CAP_NET_BIND_SERVICE}

// sandbox confines the process, which the supervisor started as the root of a
// new user namespace (mapped to an unprivileged host uid) with fresh network,
// mount, PID, IPC, UTS and cgroup namespaces.
//
// Nothing after pivot_root may need /proc or /sys: the worker never mounts
// /proc, which a sandboxed host masks and locks. The supervisor sets the
// space's network sysctls by entering its namespace.
func sandbox(init ipc.Init) error {
	if init.Container {
		return sandboxInContainer(init)
	}
	if err := checkUserNamespace(init.UID); err != nil {
		return err
	}
	// The hostname is cosmetic; don't fail if withheld.
	_ = unix.Sethostname([]byte("worker"))
	// Read once for the process's life: the new root has no certificates, and those of
	// public relays (package nostr) are checked.
	_, _ = x509.SystemCertPool()
	if err := pivotToMinimalRoot(); err != nil {
		return err
	}
	if err := os.MkdirAll(RunDir, 0o700); err != nil {
		return err
	}
	if err := setPidsLimit(init.PidsMax); err != nil {
		return err
	}
	// no_new_privs and the parent-death signal are per thread, and Go runs
	// goroutines across threads.
	if err := allThreadsPrctl(unix.PR_SET_NO_NEW_PRIVS, 1); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	if err := dropToNetCaps(); err != nil {
		return fmt.Errorf("drop capabilities: %w", err)
	}
	if err := allThreadsPrctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL)); err != nil {
		return fmt.Errorf("parent-death signal: %w", err)
	}
	return checkSandbox(netCapsMask())
}

// sandboxInContainer is sandbox where the container is the space's isolation
// and the worker has no SYS_ADMIN. The bounding set stays the container's:
// dropping from it takes SETPCAP, and under no_new_privs a non-root user's
// exec can't raise a capability anyway. No pivot_root or hostname: its root,
// /proc and /run are the container's.
func sandboxInContainer(init ipc.Init) error {
	if err := checkContainerUser(init.UID, init.GID); err != nil {
		return err
	}
	if err := setPidsLimit(init.PidsMax); err != nil {
		return err
	}
	if err := allThreadsPrctl(unix.PR_SET_NO_NEW_PRIVS, 1); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	keep, err := keepHeldNetCaps()
	if err != nil {
		return fmt.Errorf("drop capabilities: %w", err)
	}
	if err := allThreadsPrctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL)); err != nil {
		return fmt.Errorf("parent-death signal: %w", err)
	}
	return checkSandbox(keep)
}

// These ids are what keeps the worker from root's files in the container.
func checkContainerUser(uid, gid uint32) error {
	ruid, euid, suid := unix.Getresuid()
	rgid, egid, sgid := unix.Getresgid()
	for _, id := range []int{ruid, euid, suid} {
		if id != int(uid) {
			return fmt.Errorf("not running as uid %d: real, effective, saved %d %d %d", uid, ruid, euid, suid)
		}
	}
	for _, id := range []int{rgid, egid, sgid} {
		if id != int(gid) {
			return fmt.Errorf("not running as gid %d: real, effective, saved %d %d %d", gid, rgid, egid, sgid)
		}
	}
	groups, err := unix.Getgroups()
	if err != nil {
		return fmt.Errorf("getgroups: %w", err)
	}
	if len(groups) != 0 {
		return fmt.Errorf("supplementary groups %v", groups)
	}
	return nil
}

// keepHeldNetCaps keeps those of netCaps the worker holds and returns them. It
// clears the ambient and inheritable sets, so nothing passes on to a child.
func keepHeldNetCaps() (uint64, error) {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return 0, fmt.Errorf("capget: %w", err)
	}
	prm := uint64(data[0].Permitted) | uint64(data[1].Permitted)<<32
	keep := prm & netCapsMask()
	if keep&(1<<unix.CAP_NET_ADMIN) == 0 {
		return 0, errors.New("no CAP_NET_ADMIN: the container needs --cap-add NET_ADMIN")
	}
	if err := allThreadsPrctl2(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0); err != nil {
		return 0, fmt.Errorf("clear ambient caps: %w", err)
	}
	return keep, capsetAllThreads(keep)
}

func setPidsLimit(max int64) error {
	if max <= 0 {
		return nil
	}
	lim := unix.Rlimit{Cur: uint64(max), Max: uint64(max)}
	if err := unix.Setrlimit(unix.RLIMIT_NPROC, &lim); err != nil {
		return fmt.Errorf("rlimit nproc: %w", err)
	}
	return nil
}

func netCapsMask() uint64 {
	var keep uint64
	for _, c := range netCaps {
		keep |= 1 << c
	}
	return keep
}

// Lowering capabilities needs no privilege.
func capsetAllThreads(keep uint64) error {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	data[0].Effective, data[0].Permitted, data[0].Inheritable = uint32(keep), uint32(keep), 0
	data[1].Effective, data[1].Permitted, data[1].Inheritable = uint32(keep>>32), uint32(keep>>32), 0
	if _, _, e := syscall.AllThreadsSyscall(unix.SYS_CAPSET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); e != 0 {
		return fmt.Errorf("capset: %w", e)
	}
	return nil
}

// The escape defence rests on this mapping. It reads /proc, so it must run
// before pivot_root.
func checkUserNamespace(hostUID uint32) error {
	b, err := os.ReadFile("/proc/self/uid_map")
	if err != nil {
		return err
	}
	fields := strings.Fields(string(b))
	if len(fields) != 3 || fields[0] != "0" || fields[1] != strconv.FormatUint(uint64(hostUID), 10) {
		return fmt.Errorf("not in the expected user namespace: uid_map %q", strings.TrimSpace(string(b)))
	}
	if os.Getpid() != 1 {
		return errors.New("not PID 1 of its own namespace")
	}
	return nil
}

// No /proc or /sys is mounted: a masked, locked one on a sandboxed host can't
// be replaced from a child user namespace, and the worker needs neither.
func pivotToMinimalRoot() error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make mounts private: %w", err)
	}
	root, err := os.MkdirTemp("", "thinkpol-root")
	if err != nil {
		return err
	}
	if err := unix.Mount("tmpfs", root, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=0755"); err != nil {
		return fmt.Errorf("mount new root: %w", err)
	}
	for _, dir := range []string{"dev", "dev/net", "run", "tmp", "oldroot"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			return err
		}
	}
	for _, dev := range deviceNodes {
		target := filepath.Join(root, dev)
		if f, err := os.OpenFile(target, os.O_CREATE, 0o600); err != nil {
			return err
		} else {
			_ = f.Close()
		}
		if err := unix.Mount(dev, target, "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("bind %s: %w", dev, err)
		}
	}
	for _, dir := range []string{"run", "tmp"} {
		if err := unix.Mount("tmpfs", filepath.Join(root, dir), "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "mode=0755"); err != nil {
			return fmt.Errorf("mount /%s: %w", dir, err)
		}
	}
	if err := unix.PivotRoot(root, filepath.Join(root, "oldroot")); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := unix.Chdir("/"); err != nil {
		return err
	}
	if err := unix.Unmount("/oldroot", unix.MNT_DETACH); err != nil {
		return fmt.Errorf("detach old root: %w", err)
	}
	return os.Remove("/oldroot")
}

func dropToNetCaps() error {
	keep := netCapsMask()
	// The bounding-set drop needs CAP_SETPCAP in the effective set, so it
	// comes before the capset below.
	for c := 0; c <= unix.CAP_LAST_CAP; c++ {
		if keep&(1<<uint(c)) != 0 {
			continue
		}
		if err := allThreadsPrctl(unix.PR_CAPBSET_DROP, uintptr(c)); err != nil {
			return fmt.Errorf("drop capability %d from the bounding set: %w", c, err)
		}
	}
	if err := allThreadsPrctl2(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0); err != nil {
		return fmt.Errorf("clear ambient caps: %w", err)
	}
	return capsetAllThreads(keep)
}

func allThreadsPrctl(option int, arg uintptr) error { return allThreadsPrctl2(option, arg, 0) }

func allThreadsPrctl2(option int, arg2, arg3 uintptr) error {
	if _, _, e := syscall.AllThreadsSyscall(unix.SYS_PRCTL, uintptr(option), arg2, arg3); e != 0 {
		return e
	}
	return nil
}

// checkSandbox reads back the parts of the sandbox a mistake would silently
// weaken, through prctl and capget because the worker has no /proc.
func checkSandbox(keep uint64) error {
	nnp, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0)
	if err != nil || nnp != 1 {
		return fmt.Errorf("no_new_privs is %d (%v)", nnp, err)
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3, Pid: int32(os.Getpid())}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return fmt.Errorf("capget: %w", err)
	}
	eff := uint64(data[0].Effective) | uint64(data[1].Effective)<<32
	prm := uint64(data[0].Permitted) | uint64(data[1].Permitted)<<32
	if eff != keep || prm != keep {
		return fmt.Errorf("capabilities are eff %016x prm %016x, want %016x", eff, prm, keep)
	}
	if eff&(1<<unix.CAP_SYS_ADMIN) != 0 {
		return errors.New("CAP_SYS_ADMIN still held")
	}
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		return fmt.Errorf("no /dev/net/tun in the sandbox: %w", err)
	}
	return nil
}
