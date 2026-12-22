package supervisor

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

// sysctlError is a sysctl that doesn't hold what the server needs: one container mode
// found wrong (it never writes), or one namespaces mode couldn't write (a read-only
// /proc/sys).
type sysctlError struct {
	key, value string
	// need is what the server accepts ("1", "0 or 2"); set is the value
	// the fix sets.
	need, set string
	// hint is the sysctl to set at the container's start, when it isn't key
	// itself: an interface not there yet takes its default's.
	hint string
	// err is why writing it failed; nil when it wasn't written.
	err error
}

func (e *sysctlError) Error() string {
	hint := e.hint
	if hint == "" {
		hint = e.key
	}
	if e.err == nil {
		return fmt.Sprintf("sysctl %s is %s, needs %s: set it at the container's start: docker run --sysctl %s=%s",
			dotted(e.key), e.value, e.need, dotted(hint), e.set)
	}
	return fmt.Sprintf("sysctl %s is %s, needs %s, and writing it failed (%v): where /proc/sys is read-only, as in a container, set it at the start: docker run --sysctl %s=%s",
		dotted(e.key), e.value, e.need, e.err, dotted(hint), e.set)
}

func (e *sysctlError) Unwrap() error { return e.err }

func dotted(key string) string { return strings.ReplaceAll(key, "/", ".") }

func shown(v string, err error) string {
	if err != nil {
		return fmt.Sprintf("unreadable (%v)", err)
	}
	return v
}

// ensureSysctl tolerates a failed write (a read-only /proc/sys) when the value is
// acceptable anyway.
func ensureSysctl(sys netSysctls, key, want, hint string, ok func(string) bool) error {
	if v, err := sys.Read(key); err == nil && ok(v) {
		return nil
	}
	werr := sys.Write(key, want)
	v, rerr := sys.Read(key)
	if rerr == nil && ok(v) {
		return nil
	}
	if werr == nil {
		werr = errors.Join(rerr, fmt.Errorf("it reads %q after the write", v))
	}
	return &sysctlError{key: key, value: shown(v, rerr), need: want, set: want, hint: hint, err: werr}
}

// containerSysctl is a sysctl container mode needs: checked, never written. The run line
// sets it (docs/runbook-pre-controller.md "Running a relay in a container").
type containerSysctl struct {
	key string
	// need is what is accepted, set the value the run line sets.
	need, set string
	ok        func(string) bool
	// absentOK: a kernel without IPv6 has no IPv6 forwarding to set.
	absentOK bool
}

func (c containerSysctl) check(sys netSysctls) error {
	v, err := sys.Read(c.key)
	switch {
	case err == nil && c.ok(v):
		return nil
	case err != nil && c.absentOK && errors.Is(err, fs.ErrNotExist):
		return nil
	}
	return &sysctlError{key: c.key, value: shown(v, err), need: c.need, set: c.set}
}

func is1(v string) bool { return v == "1" }

// looseRPFilter: the space's asymmetric paths need loose (2) or no (0) reverse-path
// filtering.
func looseRPFilter(v string) bool { return v == "0" || v == "2" }

var containerForwardingSysctls = [2]containerSysctl{
	{key: forwardingKeys[0], need: "1", set: "1", ok: is1},
	{key: forwardingKeys[1], need: "1", set: "1", ok: is1, absentOK: true},
}

// containerSysctls are every sysctl container mode could need, whatever a map says, so
// a later map can't need one the container lacks. The unprivileged ports are for the
// listeners and the worker's resolver on 53. accept_ra is moot: Docker gives a
// container its addresses and routes, not router advertisements.
func containerSysctls(netBindService bool) []containerSysctl {
	out := []containerSysctl{
		{key: "net/ipv4/conf/all/rp_filter", need: "0 or 2", set: "2", ok: looseRPFilter},
		{key: "net/ipv4/conf/default/rp_filter", need: "0 or 2", set: "2", ok: looseRPFilter},
		containerForwardingSysctls[0],
		containerForwardingSysctls[1],
	}
	if !netBindService {
		out = append(out, containerSysctl{key: "net/ipv4/ip_unprivileged_port_start", need: "0 (or --cap-add NET_BIND_SERVICE)", set: "0",
			ok: func(v string) bool { return v == "0" }})
	}
	return out
}

func checkContainerSysctls(sys netSysctls, netBindService bool) error {
	var errs []error
	for _, c := range containerSysctls(netBindService) {
		errs = append(errs, c.check(sys))
	}
	return errors.Join(errs...)
}

// checkContainerForwarding catches sysctls changed under the server: its start checked
// both families.
func checkContainerForwarding(sys netSysctls, egress [2]bool) error {
	var errs []error
	for i, c := range containerForwardingSysctls {
		if egress[i] {
			errs = append(errs, c.check(sys))
		}
	}
	return errors.Join(errs...)
}

// initNetnsOnly are device-wide sysctls the kernel registers in the initial network
// namespace alone (net_core_table, not netns_core_table). It takes both to call a
// namespace the host's, so a kernel that makes one of them per namespace (as kernel
// 7.0 did net.core.rmem_max) doesn't refuse every container. Checked on kernel 7.0; a
// 5.10 kernel is untested.
var initNetnsOnly = [...]string{"net/core/netdev_max_backlog", "net/core/netdev_budget"}

func inInitialNetns(sys netSysctls) bool {
	for _, key := range initNetnsOnly {
		if _, err := sys.Read(key); err != nil {
			return false
		}
	}
	return true
}

// InInitialNetns is container mode's tell for the host's network namespace, exported so
// the lab can check it against a real kernel.
func InInitialNetns() bool { return inInitialNetns(procSysFS{root: "/proc/sys"}) }

// CheckConfined is nil where a server may be isolated by its container.
func CheckConfined() error { return checkConfined(procSysFS{root: "/proc/sys"}) }

// checkConfined refuses container mode where it could change a host's network. Docker
// mounts /proc/sys/net read-only in every container that isn't privileged; the
// namespace check holds whatever mounts /proc.
func checkConfined(sys netSysctls) error {
	ro, err := sys.ReadOnly()
	if err != nil {
		return fmt.Errorf("container isolation: telling whether /proc/sys/net is read-only: %w", err)
	}
	if !ro {
		return errors.New("container isolation refuses to run where /proc/sys/net is writable (a host, or a privileged container): " +
			"run it in a container started as docs/runbook-pre-controller.md says, or set \"server\": {\"isolation\": \"supervisor\"} in config.json")
	}
	if inInitialNetns(sys) {
		return errors.New("container isolation refuses to run in the host's network namespace (docker run --network host): " +
			"give the container a Docker network of its own")
	}
	return nil
}
