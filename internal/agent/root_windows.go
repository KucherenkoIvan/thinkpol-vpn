package agent

import "golang.org/x/sys/windows"

// IsRoot reports an elevated administrator or SYSTEM.
func IsRoot() bool { return windows.GetCurrentProcessToken().IsElevated() }

const howToBeRoot = "run it in an elevated terminal (Run as administrator)"
