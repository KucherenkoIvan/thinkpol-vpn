//go:build (linux && !android) || darwin

package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

const startAnswerLimit = 4 << 10

// AnswerStart starts the installed service for whoever connected to the system's
// socket, and tells them "ok" or why not. The system has let only the group
// connect; nothing is read from the caller.
func AnswerStart(ctx context.Context, conn io.Writer) error {
	return answerStart(conn, startInstalled(ctx, runTool))
}

func answerStart(conn io.Writer, err error) error {
	answer := "ok"
	if err != nil {
		answer = err.Error()
	}
	_, err = io.WriteString(conn, answer)
	return err
}

// RequestStart has the system start the service, without root, and returns its
// answer. The service runs already: that is an "ok" too.
func RequestStart(ctx context.Context) (string, error) { return requestStart(ctx, startsAt) }

func requestStart(ctx context.Context, socket string) (string, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return "", fmt.Errorf("%w (nothing listens at %s): thinkpol service install installs it", ErrNotInstalled, socket)
	}
	if errors.Is(err, fs.ErrPermission) {
		return "", fmt.Errorf("only root and the members of the group %s may start the service: %w", Group, err)
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	answer, err := io.ReadAll(io.LimitReader(conn, startAnswerLimit))
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err != nil:
		return "", err
	case len(answer) == 0:
		return "", errors.New("the system didn't take the request: try again")
	case string(answer) != "ok":
		return "", fmt.Errorf("the system didn't start the service: %s", agent.Sanitize(string(answer)))
	}
	return "ok", nil
}
