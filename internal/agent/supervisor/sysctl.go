package supervisor

import (
	"errors"
	"fmt"
	"strings"
)

// sysctlError is a sysctl that doesn't hold what the server needs and
// couldn't be written: /proc/sys read-only, as in a container.
type sysctlError struct {
	key, value, want string
	// hint is the sysctl to set at the container's start, when it isn't
	// key itself (an interface not there yet takes its default's).
	hint string
	err  error
}

func (e *sysctlError) Error() string {
	hint := e.hint
	if hint == "" {
		hint = e.key
	}
	value := e.value
	if value == "" {
		value = "unreadable"
	}
	return fmt.Sprintf("sysctl %s is %s, needs %s, and writing it failed (%v): where /proc/sys is read-only, as in a container, set it at the start: docker run --sysctl %s=%s",
		dotted(e.key), value, e.want, e.err, dotted(hint), e.want)
}

func (e *sysctlError) Unwrap() error { return e.err }

// dotted is a sysctl key as docker run --sysctl and sysctl(8) name it.
func dotted(key string) string { return strings.ReplaceAll(key, "/", ".") }

// ensureSysctl makes key hold a value ok accepts, writing want if it
// doesn't. A write that fails (a read-only /proc/sys) is tolerated when the
// value is acceptable anyway; otherwise it is a *sysctlError naming the
// sysctl, and hint (empty: key) to set at the container's start.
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
	return &sysctlError{key: key, value: v, want: want, hint: hint, err: werr}
}

// looseRPFilter accepts loose (2) or no (0) reverse-path filtering: what
// the space's asymmetric paths need (baselineSysctls).
func looseRPFilter(v string) bool { return v == "0" || v == "2" }

// containerBaseline makes the container's namespace what a space's own gets
// in namespaces mode (baselineSysctls), but forwarding: that is checked
// only for the families the space has egress in (containerForwarding).
func containerBaseline(sys netSysctls) error {
	var errs []error
	for _, k := range []string{"net/ipv4/conf/all/rp_filter", "net/ipv4/conf/default/rp_filter"} {
		errs = append(errs, ensureSysctl(sys, k, "2", "", looseRPFilter))
	}
	return errors.Join(errs...)
}

// containerForwarding makes the container's namespace forward the families
// the space has egress in. What it writes it neither records nor puts
// back: the namespace is the container's, gone with it, and the table
// forwards nothing but the space's egress. accept_ra is left alone:
// Docker gives a container its addresses and routes, not router
// advertisements, so forwarding turning those off costs nothing.
func containerForwarding(sys netSysctls, egress [2]bool) error {
	var errs []error
	for i, key := range forwardingKeys {
		if egress[i] {
			errs = append(errs, ensureSysctl(sys, key, "1", "", func(v string) bool { return v == "1" }))
		}
	}
	return errors.Join(errs...)
}
