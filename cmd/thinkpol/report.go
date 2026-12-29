package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
)

func init() {
	register(command{
		path:    "report",
		args:    "[-save] [-socket path]",
		summary: "print what to send to whoever helps you: the status, a joining, the log; no keys, join links or public addresses. With -save it goes to a file on the desktop, whose path is printed",
		run:     runReport,
	})
}

func runReport(ctx context.Context, e env, args []string) error {
	cmd := newAPICommand("report")
	save := cmd.Bool("save", false, "write it to a new file on the desktop, and print the file's path")
	if err := parseFlags(cmd.FlagSet, e, args); err != nil {
		return err
	}
	if !noArgs(cmd.FlagSet) {
		return errUsage
	}
	r := localapi.Report{Socket: *cmd.socket, Command: resolveVersion(), System: systemVersion() + " " + runtime.GOARCH, Clock: clockSays(), Service: service.HostService, Words: said}
	if !*save {
		return r.Write(ctx, e.stdout)
	}
	var text bytes.Buffer
	if err := r.Write(ctx, &text); err != nil {
		return err
	}
	host, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	path, err := saveReport(text.Bytes(), reportName(host, time.Now()), desktopFolder(home), home, os.TempDir())
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(e.stdout, path)
	return err
}

// A network may name a machine by its address, as in 192-0-2-1.example.net.
var notInName = regexp.MustCompile(`\d+-\d+-\d+-\d+|[^\pL\pN-]`)

func reportName(host string, now time.Time) string {
	host, _, _ = strings.Cut(host, ".")
	return "thinkpol-report-" + notInName.ReplaceAllString(host, "") + "-" + now.Format("2006-01-02-150405")
}

// saveReport writes to the first of dirs that takes a new file.
func saveReport(text []byte, name string, dirs ...string) (path string, err error) {
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		path = filepath.Join(dir, name+".txt")
		for n := 2; ; n++ {
			if err = writeNew(path, text); !errors.Is(err, fs.ErrExist) {
				break
			}
			path = filepath.Join(dir, fmt.Sprintf("%s-%d.txt", name, n))
		}
		if err == nil {
			return path, nil
		}
	}
	return "", err
}

func writeNew(path string, text []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the person's own folder
	if err != nil {
		return err
	}
	_, err = f.Write(text)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(path)
	}
	return err
}
