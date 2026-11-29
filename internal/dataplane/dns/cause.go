package dns

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// unprotectedError is an [ErrUnprotected] part of a Problem that names its
// cause for a person: cause is short and holds no server address, only
// what the OS calls the service or link and the match domains; detail,
// for the log, may say more.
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

// unprotected is an ErrUnprotected problem with its cause.
func unprotected(cause string, detail error) error {
	return &unprotectedError{cause: cause, detail: detail}
}

// unprotectedf is unprotected with a formatted cause and no detail.
func unprotectedf(format string, args ...any) error {
	return unprotected(fmt.Sprintf(format, args...), nil)
}

// PointingFailed is the Problem of an OS that couldn't be pointed at the
// node at all (SetSystemDNS or Update failing): the causes err names, else
// that pointing failed, with err the detail.
func PointingFailed(err error) error {
	var named *unprotectedError
	if errors.As(err, &named) {
		return fmt.Errorf("%w: pointing the system's DNS at the node failed: %w", ErrUnprotected, err)
	}
	return unprotected("pointing the system's DNS at the node failed", err)
}

// PointingFailedBeside is PointingFailed(err) beside problem, what the OS
// configuration says of itself after an Update failed with err; problem
// may hold err already (macOS keeps it, as Linux's resolv.conf does), and
// then its text is there once. An err joined from several parts' failures
// (Linux) is told part by part: only the parts problem doesn't hold.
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

// CauseUnnamed is the cause of an unprotected problem none of whose parts
// names one: an OS adapter's failure it didn't expect.
const CauseUnnamed = "unexpected, the service's log says more"

// Causes are the causes an unprotected Problem names, in its order,
// each once, with CauseUnnamed for an unprotected part that names none
// (alone when no part names one). Nil when the problem isn't unprotected
// ([Unprotected]).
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

// collectCauses adds err's causes to out, reporting whether it named any.
// Of several parts, an unprotected one that names none adds CauseUnnamed:
// a named part beside it doesn't hide it. A part that wraps nothing is a
// prefix (`fmt.Errorf("%w: %w", ErrX, problem)`), not a cause.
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

// domainList names domains for a cause: the first few, each cut to
// domainShown bytes, then how many more, so a long /etc/resolver or a
// long name doesn't make a status line of its own.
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

// domainShown is the most of a domain a cause shows, in bytes.
const domainShown = 64

// shortDomain is d cut to domainShown bytes on a rune boundary, marked
// with "…" when cut.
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
