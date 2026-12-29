package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"slices"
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

// saveReport writes to the first of dirs that takes a new file, which ends in a number of its own.
func saveReport(text []byte, name string, dirs ...string) (string, error) {
	var last error
	for _, dir := range slices.DeleteFunc(dirs, func(dir string) bool { return dir == "" }) {
		f, err := os.CreateTemp(dir, name+"-*.txt")
		if err != nil {
			last = err
			continue
		}
		_, err = f.Write(text)
		if last = errors.Join(err, f.Close()); last == nil {
			return f.Name(), nil
		}
		_ = os.Remove(f.Name())
	}
	return "", last
}
