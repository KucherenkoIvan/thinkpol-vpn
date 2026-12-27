package service

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
)

const (
	UnitPath  = "/etc/systemd/system/" + UnitName
	UnitName  = "thinkpol.service"
	PlistPath = "/Library/LaunchDaemons/" + Label + ".plist"
	Label     = "org.thinkpol.agent"

	// What starts a service that is down for a member of the group (doc.go,
	// "Quit and start").
	startSocketUnit   = "thinkpol-start.socket"
	startSocketPath   = "/etc/systemd/system/" + startSocketUnit
	startServicePath  = "/etc/systemd/system/thinkpol-start@.service"
	startLabel        = "org.thinkpol.start"
	startPlistPath    = "/Library/LaunchDaemons/" + startLabel + ".plist"
	systemdStartsAt   = "/run/thinkpol-start.sock"
	launchdStartsAt   = "/private/var/run/org.thinkpol.start.sock"
	startSocketMode   = 0o660
	startCommandWords = "service start-requested"

	// Group is the local API's group (agent.Config.APIGroup's default).
	Group               = "thinkpol"
	RestartAfterSeconds = 5
	// StopTimeoutSeconds is how long the agent has to take its data plane
	// down before the manager kills it.
	StopTimeoutSeconds = 60
	// ExitStopped is the agent's exit status under the service after any clean
	// stop but a Quit, whose zero alone keeps the service down.
	ExitStopped = 143
)

// Definition is what the service runs. It holds no settings: the node's are in
// its config.json, the member's in its preferences.pb.
type Definition struct {
	Binary string
	// CrashTrace is where a device's agent's stderr is appended; "" for a
	// server, whose stderr is the manager's: nowhere under launchd, the
	// journal under systemd (RESIDUAL-RISKS.md RR40).
	CrashTrace string
	// GroupID is Group's, as System.EnsureGroup returned it.
	GroupID string
}

// file is one of a definition's files.
type file struct {
	path string
	data []byte
}

// render is every file's content, the service's own first.
func render(files []file) []byte {
	var b bytes.Buffer
	for _, f := range files {
		b.Write(f.data)
	}
	return b.Bytes()
}

// installed is render's form of what is on disk; fs.ErrNotExist without the
// service's own file.
func installed(root string, paths ...string) ([]byte, error) {
	var b bytes.Buffer
	for i, p := range paths {
		data, err := os.ReadFile(filepath.Join(root, p))
		if err != nil && (i == 0 || !errors.Is(err, fs.ErrNotExist)) {
			return nil, err
		}
		b.Write(data)
	}
	return b.Bytes(), nil
}

func define(root string, files []file) error {
	for _, f := range files {
		if err := replaceFile(filepath.Join(root, f.path), f.data, 0o644, os.Rename); err != nil {
			return err
		}
	}
	return nil
}

// forget removes paths, the service's own last: without it the service counts as
// not installed.
func forget(root string, own string, others ...string) error {
	for _, p := range others {
		if err := os.Remove(filepath.Join(root, p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return os.Remove(filepath.Join(root, own))
}

func SystemdUnit(d Definition) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, `# Written by thinkpol service install; thinkpol service uninstall removes it.
# Settings: /etc/thinkpol/config.json; connect-on-boot:
# thinkpol connect-on-boot on|off. Drop-ins are unsupported (thinkpol diag reports them).
[Unit]
Description=thinkpol node agent
After=network.target systemd-resolved.service
StartLimitIntervalSec=0

[Service]
ExecStart=%[1]s up -service
# SIGHUP to the agent alone re-reads the map at once; a server's workers
# don't handle it, so never signal the whole unit.
ExecReload=/bin/kill -HUP $MAINPID
Restart=always
# 0 is a member's quit alone; %[5]d any other clean stop.
RestartPreventExitStatus=0
SuccessExitStatus=%[5]d
RestartSec=%[2]d
KillMode=mixed
TimeoutStopSec=%[3]d
%[4]s
[Install]
WantedBy=multi-user.target
Also=%[6]s
`, d.Binary, RestartAfterSeconds, StopTimeoutSeconds, systemdStderr(d.CrashTrace), ExitStopped, startSocketUnit)
	return b.Bytes()
}

// systemdStartSocket has no trigger limit: over it systemd closes the socket until
// root restarts it. Over MaxConnections it only drops the connection.
func systemdStartSocket() []byte {
	return fmt.Appendf(nil, `# Written by thinkpol service install; thinkpol service uninstall removes it.
[Unit]
Description=start of the thinkpol node agent for its group

[Socket]
ListenStream=%s
SocketMode=%04o
SocketGroup=%s
Accept=yes
MaxConnections=4
TriggerLimitIntervalSec=0
RemoveOnStop=yes

[Install]
WantedBy=sockets.target
`, systemdStartsAt, startSocketMode, Group)
}

func systemdStartService(d Definition) []byte {
	return fmt.Appendf(nil, `# Written by thinkpol service install; thinkpol service uninstall removes it.
[Unit]
Description=start of the thinkpol node agent for a member of its group
CollectMode=inactive-or-failed

[Service]
ExecStart=%s %s
StandardInput=socket
StandardOutput=socket
StandardError=journal
`, d.Binary, startCommandWords)
}

// systemdStderr uses append: because truncate: would empty the trace before the
// agent reads it. A server's stderr stays the journal (RESIDUAL-RISKS.md RR40).
func systemdStderr(crashTrace string) string {
	if crashTrace == "" {
		return ""
	}
	return "# The crash trace: the agent reads the previous run's, then empties it.\nStandardError=append:" + crashTrace + "\n"
}

// LaunchdPlist sets no StandardOutPath, and StandardErrorPath only for a
// device's crash trace: the agent writes no log to disk (PRD S2).
func LaunchdPlist(d Definition) []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Written by thinkpol service install; thinkpol service uninstall removes it. -->
<!-- Settings: /private/etc/thinkpol/config.json; connect-on-boot: thinkpol connect-on-boot on|off. -->
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + escape(Label) + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + escape(d.Binary) + `</string>
		<string>up</string>
		<string>-service</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<!-- 0 is a member's quit alone. -->
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ThrottleInterval</key>
	<integer>` + strconv.Itoa(RestartAfterSeconds) + `</integer>
	<key>ExitTimeOut</key>
	<integer>` + strconv.Itoa(StopTimeoutSeconds) + `</integer>
`)
	if d.CrashTrace != "" {
		b.WriteString(`	<key>StandardErrorPath</key>
	<string>` + escape(d.CrashTrace) + `</string>
`)
	}
	b.WriteString(`</dict>
</plist>
`)
	return b.Bytes()
}

// launchdStartPlist: launchd accepts each connection and runs the program with it
// as its standard input and output. The throttle is launchd's shortest, for a
// member who starts, quits and starts again.
func launchdStartPlist(d Definition) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Written by thinkpol service install; thinkpol service uninstall removes it. -->
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + startLabel + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + escape(d.Binary) + `</string>
		<string>service</string>
		<string>start-requested</string>
	</array>
	<key>inetdCompatibility</key>
	<dict>
		<key>Wait</key>
		<false/>
	</dict>
	<key>ThrottleInterval</key>
	<integer>1</integer>
	<key>Sockets</key>
	<dict>
		<key>Start</key>
		<dict>
			<key>SockPathName</key>
			<string>` + launchdStartsAt + `</string>
			<key>SockPathMode</key>
			<integer>` + strconv.Itoa(startSocketMode) + `</integer>
			<key>SockPathGroup</key>
			<integer>` + escape(d.GroupID) + `</integer>
		</dict>
	</dict>
</dict>
</plist>
`)
}

func escape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
