// Package winpipe is what both ends of the agent's Windows pipe know: the
// service makes the pipe with it, and apisocket's client checks it by it.
//
//archcheck:ports-only the client in apisocket and the service know the pipe by it
package winpipe

const (
	// Administrators is also in SYSTEM's token.
	Administrators = "S-1-5-32-544"

	// ClientRights are all a client asks for and all the group gets:
	// FILE_READ_DATA, FILE_WRITE_DATA, FILE_READ_ATTRIBUTES, READ_CONTROL (to
	// check the pipe's owner) and SYNCHRONIZE. Never GENERIC_WRITE: it holds
	// FILE_CREATE_PIPE_INSTANCE, the right to serve the pipe.
	ClientRights = 0x1 | 0x2 | 0x80 | 0x20000 | 0x100000
)
