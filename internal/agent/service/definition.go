package service

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strconv"
)

const (
	// BinaryPath's directory must be root's, writable by no one else.
	BinaryPath = "/usr/local/bin/thinkpol"
	UnitPath   = "/etc/systemd/system/" + UnitName
	UnitName   = "thinkpol.service"
	PlistPath  = "/Library/LaunchDaemons/" + Label + ".plist"
	Label      = "org.thinkpol.agent"
	// Group is the local API's group (agent.Config.APIGroup's default).
	Group               = "thinkpol"
	RestartAfterSeconds = 5
	// StopTimeoutSeconds is how long the agent has to take its data plane
	// down before the manager kills it.
	StopTimeoutSeconds = 60
)

// Definition is what the service runs. It holds no settings: the node's are in
// its config.json, the member's in the device's settings file.
type Definition struct {
	Binary string
	// CrashTrace is where a device's agent's stderr is appended; "" for a
	// server, whose stderr is the manager's: nowhere under launchd, the
	// journal under systemd (RESIDUAL-RISKS.md RR40).
	CrashTrace string
}

func SystemdUnit(d Definition) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, `# Written by thinkpol service install; thinkpol service uninstall removes it.
# Settings: config.json in the state directory; connect-on-boot:
# thinkpol connect-on-boot on|off. Drop-ins are unsupported (thinkpol diag reports them).
[Unit]
Description=thinkpol node agent
After=network.target systemd-resolved.service
StartLimitIntervalSec=0

[Service]
ExecStart=%s up -service
# SIGHUP to the agent alone re-reads the map at once; a server's workers
# don't handle it, so never signal the whole unit.
ExecReload=/bin/kill -HUP $MAINPID
Restart=always
RestartSec=%d
KillMode=mixed
TimeoutStopSec=%d
%s
[Install]
WantedBy=multi-user.target
`, d.Binary, RestartAfterSeconds, StopTimeoutSeconds, systemdStderr(d.CrashTrace))
	return b.Bytes()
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
<!-- Settings: config.json in the state directory; connect-on-boot: thinkpol connect-on-boot on|off. -->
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
	<key>KeepAlive</key>
	<true/>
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

func escape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
