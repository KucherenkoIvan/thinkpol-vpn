// Package plugins is the plugins' programs on this machine: where they are installed, how
// one is tried before that, and whom each runs as.
//
// A plugin runs only if its file, and every folder above it, can be written by nobody but
// the machine's administrator. That is checked by package program as it starts one, each
// time, a trial too ([program.Program.Run]): what was checked is what runs. [Installed] sees
// to it that what it installs passes, and that what is installed is what was tried: the
// file it is given may change any time, so it is copied first, and the copy is tried and
// moved into place.
package plugins

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	//archcheck:ignore adapter-imports a data directory that can't be trusted is one error whoever finds it, and its exit code
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

const (
	// newPlugin is a program not installed yet; no transport can be called that.
	newPlugin  = ".new"
	pluginLock = ".lock"
)

// Installed is ports.PluginGateway: Dir has the installed programs, each under its
// transport's name.
type Installed struct {
	Dir    string
	RunDir string // program.Program.Dir of a trial
	UID    uint32 // a trial's; 0, in tests, is this process's own user
}

// In has a machine's own programs in dir.
func In(dir string) Installed { return Installed{dir, runDir, TrialUID} }

// Hold makes Dir, which the programs' users pass through the data directory to: what
// else is in there nobody but its owner can read.
func (i Installed) Hold() (release func(), err error) {
	dir, err := trusteddir.Make(i.Dir)
	if err != nil {
		return nil, folder.AsConfigError(err)
	}
	defer func() { _ = dir.Close() }()
	for path, mode := range map[string]os.FileMode{i.Dir: 0o755, filepath.Dir(i.Dir): 0o711} {
		if err := os.Chmod(path, mode); err != nil { //nolint:gosec // see above
			return nil, err
		}
	}
	held, err := trusteddir.Lock(dir, pluginLock)
	if err != nil {
		return nil, err
	}
	return func() { _, _ = os.Remove(i.Path(newPlugin)), held.Close() }, nil
}

func (i Installed) Path(name string) string { return filepath.Join(i.Dir, name) }

func (i Installed) Install(name string) error { return os.Rename(i.Path(newPlugin), i.Path(name)) }

func (i Installed) Remove(path string) error {
	if filepath.Dir(path) != i.Dir {
		return nil
	}
	return os.RemoveAll(path) // no error if it is gone
}

func (i Installed) Try(ctx context.Context, file string) (domain.Plugin, error) {
	if err := copyProgram(file, i.Path(newPlugin)); err != nil {
		return domain.Plugin{}, err
	}
	var about *pluginv1.DescribeResponse
	var said bytes.Buffer
	trial, end := context.WithCancel(ctx)
	defer end()
	run := program.Program{Path: i.Path(newPlugin), Dir: i.RunDir, UID: i.UID, Log: slog.New(slog.NewTextHandler(&said, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key != "line" { // what the program wrote
				return slog.Attr{}
			}
			return a
		}}))}
	err := run.Run(trial, func(_ program.Dial, a *pluginv1.DescribeResponse) error {
		about = a
		end()
		return nil
	})
	switch {
	case ctx.Err() != nil:
		return domain.Plugin{}, fmt.Errorf("not installed: %w", ctx.Err())
	case about == nil:
		err = fmt.Errorf("not installed: it doesn't run as a transport plugin: %w", err)
		if wrote := bytes.TrimSpace(said.Bytes()); len(wrote) > 0 {
			err = fmt.Errorf("%w; it wrote:\n%s", err, wrote)
		}
		return domain.Plugin{}, err
	}
	return domain.Plugin{Name: about.GetName(), Version: about.GetVersion()}, nil
}

// copyProgram copies the bytes alone, not the capabilities or a setuid bit, over what a
// killed run left.
func copyProgram(from, to string) error {
	if fi, err := os.Stat(from); err != nil {
		return err
	} else if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s: not a file", from)
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	_ = os.Remove(to)
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700) //nolint:gosec // it is a program
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Chmod(0o755), out.Sync(), out.Close()) //nolint:gosec // its user runs it
}
