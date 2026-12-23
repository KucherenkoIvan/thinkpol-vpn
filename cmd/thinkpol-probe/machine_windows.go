package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc/mgr"
)

// systemTool is a program of Windows itself, whatever the PATH and the current
// directory hold: this runs as administrator.
func systemTool(name string) string {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		dir = `C:\Windows\System32`
	}
	return filepath.Join(dir, name)
}

func powershell(script string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, systemTool(`WindowsPowerShell\v1.0\powershell.exe`), "-NoProfile", "-NonInteractive", "-Command",
		"$ErrorActionPreference = 'Stop'; [Console]::OutputEncoding = [Text.Encoding]::UTF8; "+script)
	var errOut tail
	cmd.Stderr = &errOut
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("%w %s", err, errOut)
	}
	return string(out), err
}

// table lists what a script finds, whole columns wide.
func (r *report) table(title, script string) {
	out, err := powershell(script + " | Format-Table -AutoSize | Out-String -Width 220")
	if err != nil {
		out += text(err)
	}
	r.list(title, out)
}

func value(path, name string) string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE)
	if err != nil {
		return "none"
	}
	defer func() { _ = k.Close() }()
	if s, _, err := k.GetStringValue(name); err == nil {
		return s
	}
	n, _, err := k.GetIntegerValue(name)
	if err != nil {
		return "none"
	}
	return strconv.FormatUint(n, 10)
}

func services() (map[string]windows.SERVICE_STATUS_PROCESS, error) {
	m, err := mgr.Connect()
	if err != nil {
		return nil, err
	}
	defer func() { _ = m.Disconnect() }()
	buf := make([]byte, 256<<10) // the most Windows fills in one call
	all := map[string]windows.SERVICE_STATUS_PROCESS{}
	var resume uint32
	for {
		var needed, n uint32
		err := windows.EnumServicesStatusEx(m.Handle, windows.SC_ENUM_PROCESS_INFO, windows.SERVICE_WIN32, windows.SERVICE_STATE_ALL,
			&buf[0], uint32(len(buf)), &needed, &n, &resume, nil)
		if err != nil && !errors.Is(err, windows.ERROR_MORE_DATA) {
			return nil, err
		}
		for _, s := range unsafe.Slice((*windows.ENUM_SERVICE_STATUS_PROCESS)(unsafe.Pointer(&buf[0])), n) {
			all[windows.UTF16PtrToString(s.ServiceName)] = s.ServiceStatusProcess
		}
		if err == nil {
			return all, nil
		}
	}
}

func checkMachine(r *report) {
	const current = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`
	r.printf("Windows: %s, edition %s, %s, build %s.%s\n", value(current, "ProductName"), value(current, "EditionID"),
		value(current, "DisplayVersion"), value(current, "CurrentBuild"), value(current, "UBR"))
	smart := value(`SYSTEM\CurrentControlSet\Control\CI\Policy`, "VerifiedAndReputablePolicyState")
	r.answer("Do unsigned programs run?", true, "this one does; Smart App Control: %s (0 off, 1 on, 2 evaluating)", smart)
	uac := value(`SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`, "EnableLUA")
	r.answer("Do ordinary programs run without administrator rights (UAC)?", uac != "0", "EnableLUA %s", uac)
	r.printf("Fast Startup (HiberbootEnabled): %s\n", value(`SYSTEM\CurrentControlSet\Control\Session Manager\Power`, "HiberbootEnabled"))

	all, err := services()
	for _, s := range []struct{ name, what string }{
		{"BFE", "filtering platform"}, {"mpssvc", "Defender Firewall"}, {"netprofm", "network list"}, {"Dnscache", "DNS client"},
	} {
		st, there := all[s.name]
		r.ask(fmt.Sprintf("Is the %s service (%s) there and running?", s.what, s.name), st.CurrentState == windows.SERVICE_RUNNING, err, "there %v, state %d", there, st.CurrentState)
	}
	// Setting the category it already has shows the call works and changes nothing.
	out, err := powershell("$p = Get-NetConnectionProfile | Select-Object -First 1; $p | Set-NetConnectionProfile -NetworkCategory $p.NetworkCategory; $p.NetworkCategory")
	r.ask("Can a network's category (Private, Public) be read and set?", strings.TrimSpace(out) != "", err, "%s, set to the same", out)

	r.table("Adapters", "Get-NetAdapter | Sort-Object ifIndex | Select-Object ifIndex, Name, InterfaceDescription, Status, InterfaceGuid")
	r.table("Interfaces", "Get-NetIPInterface | Sort-Object ifIndex | Select-Object ifIndex, InterfaceAlias, AddressFamily, InterfaceMetric, NlMtu, ConnectionState")
	r.table("Routes", "Get-NetRoute | Sort-Object AddressFamily, DestinationPrefix | Select-Object ifIndex, DestinationPrefix, NextHop, RouteMetric")
	r.table("Defender Firewall's profiles", "Get-NetFirewallProfile | Select-Object Name, Enabled, DefaultInboundAction, DefaultOutboundAction")
}
