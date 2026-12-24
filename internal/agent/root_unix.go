//go:build unix

package agent

import "os"

func IsRoot() bool { return os.Geteuid() == 0 }

const (
	howToBeRoot   = "run it as root (sudo)"
	howToRollBack = "`sudo thinkpol rollback`"
)
