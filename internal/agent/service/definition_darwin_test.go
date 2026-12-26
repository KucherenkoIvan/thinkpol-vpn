package service

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// launchd's own reader accepts a device's plist: plutil -lint, then plutil's JSON
// of it, on a copy in the test's directory (plutil only reads it).
func TestPlutilReadsTheLaunchdPlist(t *testing.T) {
	var got struct {
		Label            string
		ProgramArguments []string
		Env              map[string]string `json:"EnvironmentVariables"`
		RunAtLoad        bool
		KeepAlive        map[string]bool
		ThrottleInterval int
		ExitTimeOut      int
		StderrPath       string `json:"StandardErrorPath"`
	}
	plutil(t, LaunchdPlist(Definition{Binary: BinaryPath, CrashTrace: trace}), &got)
	if got.Label != Label || strings.Join(got.ProgramArguments, " ") != BinaryPath+" up -service" ||
		len(got.Env) != 0 || !got.RunAtLoad || !maps.Equal(got.KeepAlive, map[string]bool{"SuccessfulExit": false}) ||
		got.ThrottleInterval != RestartAfterSeconds || got.ExitTimeOut != StopTimeoutSeconds || got.StderrPath != trace {
		t.Fatalf("plutil reads %+v", got)
	}
}

// The start job hands each of the group's connections to a program of its own.
func TestPlutilReadsTheStartPlist(t *testing.T) {
	type socket struct {
		SockPathName                string
		SockPathMode, SockPathGroup int
	}
	var got struct {
		Label                string
		ProgramArguments     []string
		InetdCompatibility   map[string]bool `json:"inetdCompatibility"`
		Sockets              map[string]socket
		RunAtLoad, KeepAlive bool
	}
	plutil(t, launchdStartPlist(deviceDefinition), &got)
	if got.Label != startLabel || strings.Join(got.ProgramArguments, " ") != BinaryPath+" "+startCommandWords || got.RunAtLoad || got.KeepAlive ||
		!maps.Equal(got.InetdCompatibility, map[string]bool{"Wait": false}) ||
		!maps.Equal(got.Sockets, map[string]socket{"Start": {"/private/var/run/org.thinkpol.start.sock", 0o660, 387}}) {
		t.Fatalf("plutil reads %+v", got)
	}
}

func plutil(t *testing.T, plist []byte, into any) {
	t.Helper()
	if _, err := os.Stat("/usr/bin/plutil"); err != nil {
		t.Skip("no plutil")
	}
	path := filepath.Join(t.TempDir(), "a.plist")
	if err := os.WriteFile(path, plist, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/usr/bin/plutil", "-lint", path).CombinedOutput(); err != nil {
		t.Fatalf("plutil -lint: %v\n%s", err, out)
	}
	out, err := exec.Command("/usr/bin/plutil", "-convert", "json", "-o", "-", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, into); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
