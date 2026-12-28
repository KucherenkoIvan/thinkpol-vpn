package localapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

var groupName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)

// systemGroup looks in Directory Services, where macOS keeps groups made with dscl
// or System Settings.
func systemGroup(name string) string {
	if !groupName.MatchString(name) {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), dsTimeout)
	defer cancel()
	out, err := runBounded(ctx, "/usr/bin/dscl", ".", "-read", "/Groups/"+name, "PrimaryGroupID")
	if err != nil {
		return ""
	}
	return parsePrimaryGroupID(string(out))
}

func parsePrimaryGroupID(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "PrimaryGroupID:"); ok {
			if gid, err := strconv.ParseUint(strings.TrimSpace(v), 10, 32); err == nil {
				return strconv.FormatUint(gid, 10)
			}
			return ""
		}
	}
	return ""
}

// systemMembership asks dsmemberutil, as the file system's group checks do: unlike
// LOCAL_PEERCRED, it isn't limited to the login's groups or to their first 16.
func systemMembership() Membership {
	return newCachedMembership(dsmemberutil{run: runBounded})
}

// runBounded stops reading a killed tool's output after dsWaitDelay.
func runBounded(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = dsWaitDelay
	return cmd.Output()
}

const dsWaitDelay = time.Second

type dsmemberutil struct {
	run func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func (d dsmemberutil) IsMember(ctx context.Context, uid, gid string) (bool, error) {
	out, err := d.run(ctx, "/usr/bin/dsmemberutil", "checkmembership", "-u", uid, "-g", gid)
	if err != nil {
		if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && len(bytes.TrimSpace(ee.Stderr)) > 0 {
			return false, fmt.Errorf("dsmemberutil: %w: %s", err, clip(agent.Sanitize(string(bytes.TrimSpace(ee.Stderr)))))
		}
		return false, fmt.Errorf("dsmemberutil: %w", err)
	}
	return parseCheckMembership(string(out))
}

func parseCheckMembership(out string) (bool, error) {
	out = strings.TrimSpace(out)
	switch out {
	case "user is a member of the group":
		return true, nil
	case "user is not a member of the group":
		return false, nil
	}
	return false, fmt.Errorf("dsmemberutil: unexpected answer %q", clip(out))
}

func clip(s string) string {
	if len(s) > unexpectedMax {
		return s[:unexpectedMax] + "…"
	}
	return s
}

const unexpectedMax = 200
