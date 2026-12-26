//go:build !android

package program_test

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

// A program that others than root can replace isn't started, whoever runs the test.
func TestProgramOthersCanChangeIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "theirs")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o777); err != nil { //nolint:gosec // on purpose
		t.Fatal(err)
	}
	p := &program.Program{Path: path, Dir: filepath.Join(dir, "runs"), Log: slog.New(slog.DiscardHandler), UID: 12345,
		Pass: func(on bool) error {
			if on {
				t.Error("its user was let out")
			}
			return nil
		}}
	err := p.Run(t.Context(), func(program.Dial, *pluginv1.DescribeResponse) error { t.Error("it ran"); return nil })
	var ended *program.EndError
	if !errors.As(err, &ended) || ended.Reason != program.Refused {
		t.Errorf("ended with %v, want reason %s", err, program.Refused)
	}
}
