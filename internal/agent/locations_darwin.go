package agent

// The real directories: the trusted walk refuses symlinks, and /etc and /var are
// two. /Library/Caches is writable by everyone, so the walk refuses it too.
const (
	DefaultConfigPath = "/private/etc/thinkpol/" + ConfigFile
	DefaultDataDir    = "/private/var/lib/thinkpol"
	DefaultCacheDir   = "/private/var/db/thinkpol-cache"
)
