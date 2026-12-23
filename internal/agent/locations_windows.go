package agent

import (
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

// One directory holds the four places: %ProgramData%\thinkpol, whose access list
// alone keeps every other user out.
var (
	DefaultDataDir    = filepath.Join(winhost.ProgramData(), "thinkpol")
	DefaultConfigPath = filepath.Join(DefaultDataDir, ConfigFile)
	DefaultCacheDir   = filepath.Join(DefaultDataDir, "cache")

	hostLockPath = filepath.Join(netcfg.StateDir(), "agent.lock")
)
