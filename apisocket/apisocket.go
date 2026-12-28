package apisocket

import "runtime"

// Default is where the installed thinkpol listens: a pipe on Windows, under a prefix where
// only administrators may create one, so no one else can take its name while the agent is down.
// On macOS not under /var/run, which is group-writable (root:daemon 0775) and
// so fails the API's parent check, and not under /var, a symlink:
// /private/var/db is root's alone all the way up. Not inside netcfg.StateDir
// either, which is 0700: the API group couldn't reach the socket.
func Default() string {
	switch runtime.GOOS {
	case "windows":
		return `\\.\pipe\ProtectedPrefix\Administrators\thinkpol\api`
	case "darwin":
		return "/private/var/db/thinkpol-api/api.sock"
	}
	return "/run/thinkpol-api/api.sock"
}

// What a client knows of the Windows pipe, and the server makes it with.
const (
	// Administrators is also in SYSTEM's token.
	Administrators = "S-1-5-32-544"

	// PipeClientRights are all a client asks for and all the group gets:
	// FILE_READ_DATA, FILE_WRITE_DATA, FILE_READ_ATTRIBUTES, READ_CONTROL (to
	// check the pipe's owner) and SYNCHRONIZE. Never GENERIC_WRITE: it holds
	// FILE_CREATE_PIPE_INSTANCE, the right to serve the pipe.
	PipeClientRights = 0x1 | 0x2 | 0x80 | 0x20000 | 0x100000
)
