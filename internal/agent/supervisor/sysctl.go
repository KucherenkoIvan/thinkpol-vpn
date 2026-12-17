package supervisor

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

// sysctlError is a sysctl that doesn't hold what the server needs: one
// container mode found wrong (it never writes), or one namespaces mode
// couldn't write (a read-only /proc/sys).
type sysctlError struct {
	key, value string
	// need is what the server accepts ("1", "0 or 2"); set is the value
	// the fix sets.
	need, set string
	// hint is the sysctl to set at the container's start, when it isn't
	// key itself (an interface not there yet takes its default's).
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

// dotted is a sysctl key as docker run --sysctl and sysctl(8) name it.
func dotted(key string) string { return strings.ReplaceAll(key, "/", ".") }

// shown is a sysctl's value for an error: what it read, or why it couldn't.
func shown(v string, err error) string {
	if err != nil {
		return fmt.Sprintf("unreadable (%v)", err)
	}
	return v
}

// ensureSysctl makes key hold a value ok accepts, writing want if it
// doesn't (namespaces mode). A write that fails (a read-only /proc/sys) is
// tolerated when the value is acceptable anyway; otherwise it is a
// *sysctlError naming the sysctl, and hint (empty: key) to set at the
// container's start.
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

// containerSysctl is a sysctl container mode needs: checked, never
// written. The run line sets it (docs/runbook-pre-controller.md "Running
// a relay in a container").
type containerSysctl struct {
	key string
	// need is what is accepted, set the value the run line sets.
	need, set string
	ok        func(string) bool
	// absentOK: a kernel without the sysctl needs none (IPv6 forwarding
	// where the kernel has no IPv6).
	absentOK bool
}

// check reads the sysctl: a *sysctlError naming its --sysctl when it
// doesn't hold what is needed.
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

// looseRPFilter accepts loose (2) or no (0) reverse-path filtering: what
// the space's asymmetric paths need (baselineSysctls).
func looseRPFilter(v string) bool { return v == "0" || v == "2" }

// containerForwardingSysctls are the container's forwarding switches,
// IPv4 then IPv6 (forwardingKeys).
var containerForwardingSysctls = [2]containerSysctl{
	{key: forwardingKeys[0], need: "1", set: "1", ok: is1},
	{key: forwardingKeys[1], need: "1", set: "1", ok: is1, absentOK: true},
}

// containerSysctls are every sysctl container mode could need, whatever
// a map says, so a later map can't need one the container lacks: what a
// space's own namespace gets in namespaces mode (baselineSysctls), loose
// reverse-path filtering and forwarding in both families, and, unless the
// container gives NET_BIND_SERVICE, every port bindable without it (the
// listeners, and the worker's resolver on 53). accept_ra is moot:
// Docker gives a container its addresses and routes, not router
// advertisements, so forwarding turning those off costs nothing.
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

// checkContainerSysctls checks every sysctl container mode needs at its
// start: one error per sysctl that doesn't hold it.
func checkContainerSysctls(sys netSysctls, netBindService bool) error {
	var errs []error
	for _, c := range containerSysctls(netBindService) {
		errs = append(errs, c.check(sys))
	}
	return errors.Join(errs...)
}

// checkContainerForwarding checks the container forwards the families
// egress names: the start checked both, so this only holds where the
// container's sysctls changed under the server.
func checkContainerForwarding(sys netSysctls, egress [2]bool) error {
	var errs []error
	for i, c := range containerForwardingSysctls {
		if egress[i] {
			errs = append(errs, c.check(sys))
		}
	}
	return errors.Join(errs...)
}

// initNetnsOnly are device-wide sysctls the kernel registers in the
// initial network namespace alone (net_core_table, not the per-namespace
// netns_core_table): no other namespace has them. It takes both to call a
// namespace the host's, so a kernel that makes one of them per namespace
// (as kernel 7.0 did net.core.rmem_max) doesn't refuse every container;
// a kernel without either can't be told, and the read-only /proc/sys/net
// check stands alone. Checked on kernel 7.0; a 5.10 kernel is untested.
var initNetnsOnly = [...]string{"net/core/netdev_max_backlog", "net/core/netdev_budget"}

// inInitialNetns reports whether sys are the initial network
// namespace's: every initNetnsOnly key is there.
func inInitialNetns(sys netSysctls) bool {
	for _, key := range initNetnsOnly {
		if _, err := sys.Read(key); err != nil {
			return false
		}
	}
	return true
}

// InInitialNetns reports whether the calling process is in the host's
// network namespace, as container mode tells it: what thinkpol dev netns
// prints, for the lab to check the tell against a real kernel.
func InInitialNetns() bool { return inInitialNetns(procSysFS{root: "/proc/sys"}) }

// CheckConfined is container mode's check that the process runs in a
// container of its own (checkConfined), for a caller that only asks: nil
// where a server may be isolated by its container.
func CheckConfined() error { return checkConfined(procSysFS{root: "/proc/sys"}) }

// checkConfined refuses container mode where it could change a host's
// network rather than a container's: where /proc/sys/net is writable (a
// host, or a privileged container), or in the initial network namespace
// (docker run --network host, inInitialNetns). The first is what Docker
// gives every container that isn't privileged; the second holds whatever
// mounts /proc.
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
