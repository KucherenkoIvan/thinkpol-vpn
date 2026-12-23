//go:build !darwin && !windows

package agent

const (
	DefaultConfigPath = "/etc/thinkpol/" + ConfigFile
	DefaultDataDir    = "/var/lib/thinkpol"
	DefaultCacheDir   = "/var/cache/thinkpol"
)
