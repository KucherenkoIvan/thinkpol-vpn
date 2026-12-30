package apisocket

import "runtime"

// On Windows the pipe is under a prefix where only administrators may create one,
// so no one else can take its name while the agent is down.
// On macOS not under /var/run, which is group-writable (root:daemon 0775) and
// so fails the API's parent check, and not under /var, a symlink:
// /private/var/db is root's alone all the way up. Not inside netcfg.StateDir
// either, which is 0700: the API group couldn't reach the socket.

// Default returns where an installed service listens on this system: the path of a Unix
// socket, or on Windows the name of a pipe. A service may be set up to listen elsewhere, so
// let the user name another path.
func Default() string {
	switch runtime.GOOS {
	case "windows":
		return `\\.\pipe\ProtectedPrefix\Administrators\thinkpol\api`
	case "darwin":
		return "/private/var/db/thinkpol-api/api.sock"
	}
	return "/run/thinkpol-api/api.sock"
}
