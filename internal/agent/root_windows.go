package agent

import "golang.org/x/sys/windows"

// IsRoot reports an elevated administrator or SYSTEM.
func IsRoot() bool { return windows.GetCurrentProcessToken().IsElevated() }

const (
	howToBeRoot = "run it in an elevated terminal (Run as administrator)"
	// Windows starts a stopped service again within seconds.
	howToRollBack = "`thinkpol rollback` in an elevated terminal (after `sc.exe config thinkpol start= disabled` and `sc.exe stop thinkpol`, or Windows starts the agent again)"
)
