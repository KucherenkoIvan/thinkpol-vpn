package dns

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// cause is for a person: short, and with no server address. detail, for the
// log, may say more.
type unprotectedError struct {
	cause  string
	detail error
}

func (e *unprotectedError) Error() string {
	if e.detail == nil {
		return ErrUnprotected.Error() + ": " + e.cause
	}
	return ErrUnprotected.Error() + ": " + e.cause + ": " + e.detail.Error()
}

func (e *unprotectedError) Is(target error) bool { return target == ErrUnprotected }

func (e *unprotectedError) Unwrap() error { return e.detail }

func unprotected(cause string, detail error) error {
	return &unprotectedError{cause: cause, detail: detail}
}

func unprotectedf(format string, args ...any) error {
	return unprotected(fmt.Sprintf(format, args...), nil)
}

// PointingFailed is the Problem of an OS that couldn't be pointed at the node
// at all.
func PointingFailed(err error) error {
	var named *unprotectedError
	if errors.As(err, &named) {
		return fmt.Errorf("%w: pointing the system's DNS at the node failed: %w", ErrUnprotected, err)
	}
	return unprotected("pointing the system's DNS at the node failed", err)
}

// PointingFailedBeside joins PointingFailed(err) with problem, the OS
// configuration's own. problem may hold parts of err already: their text is
// there once.
func PointingFailedBeside(err, problem error) error {
	parts := []error{err}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		parts = j.Unwrap()
	}
	var untold []error
	for _, p := range parts {
		if !errors.Is(problem, p) {
			untold = append(untold, p)
		}
	}
	switch len(untold) {
	case 0:
	case 1:
		return errors.Join(PointingFailed(untold[0]), problem)
	default:
		return errors.Join(PointingFailed(errors.Join(untold...)), problem)
	}
	var named *unprotectedError
	if errors.As(err, &named) {
		return problem // with err's causes
	}
	return errors.Join(PointingFailed(nil), problem)
}

// CauseUnnamed is an OS adapter's failure it didn't expect.
const CauseUnnamed = "unexpected, the service's log says more"

// Causes has CauseUnnamed for an unprotected part that names none. Nil when
// the problem isn't unprotected.
func Causes(problem error) []string {
	if !Unprotected(problem) {
		return nil
	}
	var out []string
	if !collectCauses(problem, &out) {
		addCause(&out, CauseUnnamed)
	}
	return out
}

// collectCauses reports whether err named any cause. A named part doesn't hide
// an unprotected one that names none. A part that wraps nothing is a prefix
// (`fmt.Errorf("%w: %w", ErrX, problem)`), not a cause.
func collectCauses(err error, out *[]string) bool {
	switch e := err.(type) {
	case nil:
	case *unprotectedError:
		addCause(out, e.cause)
		return true
	case interface{ Unwrap() []error }:
		named := false
		for _, part := range e.Unwrap() {
			if collectCauses(part, out) {
				named = true
				continue
			}
			if wraps(part) && Unprotected(part) {
				addCause(out, CauseUnnamed)
				named = true
			}
		}
		return named
	case interface{ Unwrap() error }:
		return collectCauses(e.Unwrap(), out)
	}
	return false
}

func wraps(err error) bool {
	switch err.(type) {
	case interface{ Unwrap() []error }, interface{ Unwrap() error }:
		return true
	}
	return false
}

func addCause(out *[]string, cause string) {
	for _, c := range *out {
		if c == cause {
			return
		}
	}
	*out = append(*out, cause)
}

// Cut short so a long /etc/resolver or a long name doesn't make a status line
// of its own.
func domainList(domains []string) string {
	const shown = 3
	list := make([]string, 0, shown)
	for _, d := range domains[:min(len(domains), shown)] {
		list = append(list, shortDomain(d))
	}
	if len(domains) <= shown {
		return strings.Join(list, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(list, ", "), len(domains)-shown)
}

// In bytes.
const domainShown = 64

func shortDomain(d string) string {
	if len(d) <= domainShown {
		return d
	}
	cut := domainShown
	for cut > 0 && !utf8.RuneStart(d[cut]) {
		cut--
	}
	return d[:cut] + "…"
}
