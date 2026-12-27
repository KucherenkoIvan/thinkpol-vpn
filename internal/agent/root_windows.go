package agent

import "github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"

// IsRoot reports an elevated administrator or SYSTEM.
func IsRoot() bool { return winhost.Elevated() }

const (
	howToBeRoot = "run it in an elevated terminal (Run as administrator)"
	// Windows starts a stopped service again within seconds.
	howToRollBack = "`thinkpol rollback` in an elevated terminal (after `sc.exe config thinkpol start= disabled` and `sc.exe stop thinkpol`, or Windows starts the agent again)"
)

var ErrPrepareNeedsRoot = &NeedsRootError{Why: "prepare writes under Program Files and ProgramData"}
