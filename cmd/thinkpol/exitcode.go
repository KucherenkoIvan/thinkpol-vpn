package main

import (
	"errors"
	"flag"
	"io/fs"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// BSD sysexits.h's codes, a contract scripts branch on
// (docs/design/api-overview.md, "Verdicts"). exitCode alone picks one.
const (
	exitOK          = 0
	exitFailure     = 1  // not reached, even failing closed
	exitUsage       = 64 // EX_USAGE
	exitNoInput     = 66 // EX_NOINPUT: a named input is missing
	exitUnavailable = 69 // EX_UNAVAILABLE: the service isn't running (or, after a failed service update, isn't back as it was)
	exitTempFail    = 75 // EX_TEMPFAIL: busy, try again
	exitNoPerm      = 77 // EX_NOPERM
	exitConfig      = 78 // EX_CONFIG
	exitStopped     = service.ExitStopped
)

// First match wins, and the order is the tie-break: a ConfigError wrapping a
// named input's ENOENT stays 78. An errno alone is never matched: a missing
// or refused file deep in a command is 1, unless the command named it as its
// input (inputError).
var exitCodes = []struct {
	code int
	is   func(error) bool
}{
	{exitOK, func(err error) bool { return errors.Is(err, flag.ErrHelp) }},
	{exitStopped, func(err error) bool { return errors.Is(err, errStopped) }},
	{exitUsage, func(err error) bool {
		return errors.Is(err, errUsage) || errors.Is(err, errUsagePrinted) || errors.As(err, new(argsError))
	}},
	{exitConfig, func(err error) bool { return errors.As(err, new(*agent.ConfigError)) }},
	{exitTempFail, func(err error) bool {
		return errors.Is(err, agent.ErrAnotherAgent) || errors.Is(err, service.ErrUpdateRunning) || errors.Is(err, trusteddir.ErrLocked)
	}},
	{exitUnavailable, func(err error) bool { return errors.Is(err, service.ErrNotBack) }},
	{exitNoPerm, func(err error) bool { return errors.As(err, new(*agent.NeedsRootError)) }},
	{exitNoInput, func(err error) bool { return errors.As(err, new(inputError)) && errors.Is(err, fs.ErrNotExist) }},
	{exitNoPerm, func(err error) bool { return errors.As(err, new(inputError)) && errors.Is(err, fs.ErrPermission) }},
}

// A test fails on a localapi refusal with no row here.
var refusalExits = map[string]int{
	localapi.ErrPermissionDenied.Code():       exitNoPerm,
	localapi.ErrRootOnly.Code():               exitNoPerm,
	localapi.ErrMembershipUnknown.Code():      exitTempFail,
	localapi.ErrMembershipCheckFailed.Code():  exitFailure,
	localapi.ErrClosedOff.Code():              exitFailure,
	localapi.ErrNotRunning.Code():             exitUnavailable,
	localapi.ErrSplitTunnelUnavailable.Code(): exitFailure,
	localapi.ErrSplitTunnelNotEnforced.Code(): exitFailure,
	localapi.ErrSplitTunnelIncomplete.Code():  exitFailure,
	localapi.ErrUnknownSplitTunnel.Code():     exitUsage,
	localapi.ErrDNSUnprotected.Code():         exitFailure,
	localapi.ErrHostNotRestored.Code():        exitFailure,
	localapi.ErrNoSpace.Code():                exitFailure,
	localapi.ErrAlreadyInSpace.Code():         exitFailure,
	localapi.ErrNotJoining.Code():             exitFailure,
	localapi.ErrBadLink.Code():                exitUsage,
	localapi.ErrNothingAsked.Code():           exitUsage,
	localapi.ErrBadName.Code():                exitUsage,
	localapi.ErrConfigDiffers.Code():          exitFailure,
	localapi.ErrServiceDown.Code():            exitUnavailable,
	localapi.ErrServiceNotAnswering.Code():    exitUnavailable,
	localapi.ErrServiceRestarted.Code():       exitUnavailable,
	localapi.ErrStartFailed.Code():            exitFailure,
	localapi.ErrKillSwitchNotEnforced.Code():  exitFailure,
	localapi.ErrMapRefused.Code():             exitFailure,
	localapi.ErrMapNotNewer.Code():            exitFailure,
	localapi.ErrUnknownNode.Code():            exitUsage,
	localapi.ErrUnknownMode.Code():            exitUsage,
	localapi.ErrNoExit.Code():                 exitFailure,
	localapi.ErrBadAddressRule.Code():         exitUsage,
	localapi.ErrFallbackOnly.Code():           exitFailure,
	localapi.ErrUnknownExit.Code():            exitUsage,
	localapi.ErrUnknownTransport.Code():       exitUsage,
}

func exitCode(err error) int {
	if err == nil {
		return exitOK
	}
	for _, c := range exitCodes {
		if c.is(err) {
			return c.code
		}
	}
	var refusal localapi.Error
	if errors.As(err, &refusal) {
		if code, ok := refusalExits[refusal.Code()]; ok {
			return code
		}
	}
	return exitFailure
}

// argsError is arguments refused with a reason, printed instead of the
// synopsis errUsage prints.
type argsError struct{ error }

func (e argsError) Unwrap() error { return e.error }

// inputError is a failure to open an input the command line names.
type inputError struct{ error }

func (e inputError) Unwrap() error { return e.error }

func input(err error) error {
	if err == nil {
		return nil
	}
	return inputError{err}
}

// inputAt marks err as an inputError when it is a path error at one of paths,
// at a directory above one, or, for dirs, at a file directly in one. It is
// for commands that also open files the command line doesn't name.
func inputAt(err error, paths, dirs []string) error {
	var pe *fs.PathError
	if err == nil || !errors.As(err, &pe) {
		return err
	}
	at, aerr := filepath.Abs(pe.Path)
	if aerr != nil {
		return err
	}
	for _, p := range append(paths, dirs...) {
		if p, perr := filepath.Abs(p); perr == nil && within(at, p) {
			return inputError{err}
		}
	}
	for _, d := range dirs {
		if d, derr := filepath.Abs(d); derr == nil && filepath.Dir(at) == d {
			return inputError{err}
		}
	}
	return err
}

// within reports whether path is p or a directory above it.
func within(path, p string) bool {
	for {
		if path == p {
			return true
		}
		up := filepath.Dir(p)
		if up == p {
			return false
		}
		p = up
	}
}
