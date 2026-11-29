package dns

import (
	"errors"
	"fmt"
	"strings"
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

// CauseUnnamed is the cause of an unprotected problem none of whose parts
// names one: an OS adapter's failure it didn't expect.
const CauseUnnamed = "unexpected, the service's log says more"

// Causes are the causes an unprotected Problem names, in its order,
// each once; CauseUnnamed alone when it names none. Nil when the problem
// isn't unprotected ([Unprotected]).
func Causes(problem error) []string {
	if !Unprotected(problem) {
		return nil
	}
	var out []string
	collectCauses(problem, &out)
	if len(out) == 0 {
		return []string{CauseUnnamed}
	}
	return out
}

func collectCauses(err error, out *[]string) {
	switch e := err.(type) {
	case nil:
	case *unprotectedError:
		for _, c := range *out {
			if c == e.cause {
				return
			}
		}
		*out = append(*out, e.cause)
	case interface{ Unwrap() []error }:
		for _, part := range e.Unwrap() {
			collectCauses(part, out)
		}
	case interface{ Unwrap() error }:
		collectCauses(e.Unwrap(), out)
	}
}

// domainList names domains for a cause: the first few, then how many
// more, so a long /etc/resolver doesn't make a status line of its own.
func domainList(domains []string) string {
	const shown = 3
	if len(domains) <= shown {
		return strings.Join(domains, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(domains[:shown], ", "), len(domains)-shown)
}

// isUnprotected is errors.Is(err, ErrUnprotected), for a cause that
// mustn't be wrapped in ErrUnprotected twice.
func isUnprotected(err error) bool { return errors.Is(err, ErrUnprotected) }
