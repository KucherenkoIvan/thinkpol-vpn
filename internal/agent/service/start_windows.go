package service

import (
	"context"
	"errors"
	"fmt"
	"io"

	"golang.org/x/sys/windows"
)

// AnswerStart is macOS's and Linux's: here the group has the right to start the
// service.
func AnswerStart(context.Context, io.Writer) error { return errors.ErrUnsupported }

// RequestStart asks for no more than the right to start the service: package mgr
// opens everything with all rights, which only an administrator has.
func RequestStart(context.Context) (string, error) {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return "", fmt.Errorf("opening the service manager: %w", err)
	}
	defer func() { _ = windows.CloseServiceHandle(m) }()
	name, err := windows.UTF16PtrFromString(ServiceName)
	if err != nil {
		return "", err
	}
	s, err := windows.OpenService(m, name, windows.SERVICE_START)
	switch {
	case errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST):
		return "", fmt.Errorf("%w: thinkpol service install installs it", ErrNotInstalled)
	case errors.Is(err, windows.ERROR_ACCESS_DENIED):
		return "", fmt.Errorf("only administrators and the members of the group %s may start the service: %w", Group, err)
	case err != nil:
		return "", fmt.Errorf("opening the service %s: %w", ServiceName, err)
	}
	defer func() { _ = windows.CloseServiceHandle(s) }()
	if err := windows.StartService(s, 0, nil); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return "", fmt.Errorf("starting the service: %w", err)
	}
	return "ok", nil
}

// groupSID looks among this machine's own groups, never a domain's.
func groupSID(name string) (string, error) {
	host, err := windows.ComputerName()
	if err != nil {
		return "", err
	}
	sid, _, _, err := windows.LookupSID("", host+`\`+name)
	if err != nil {
		return "", err
	}
	return sid.String(), nil
}
