package localapi

import (
	"fmt"
	"slices"
)

// The parts of the Windows pipe that decide who gets in, apart from the calls so
// that every OS tests them.

const (
	// sidAdministrators is also in SYSTEM's token.
	sidAdministrators = "S-1-5-32-544"

	// pipeClientRights are all a client asks for and all the group gets:
	// FILE_READ_DATA, FILE_WRITE_DATA, FILE_READ_ATTRIBUTES, READ_CONTROL (to
	// check the pipe's owner) and SYNCHRONIZE. Never GENERIC_WRITE: it holds
	// FILE_CREATE_PIPE_INSTANCE, the right to serve the pipe.
	pipeClientRights = 0x1 | 0x2 | 0x80 | 0x20000 | 0x100000

	groupEnabled     = 0x4  // SE_GROUP_ENABLED
	groupUseDenyOnly = 0x10 // SE_GROUP_USE_FOR_DENY_ONLY
)

// pipeSDDL is the pipe's owner and rights. Only SYSTEM and an elevated
// administrator can make Administrators an owner, which is how a client knows the
// server. The group's members are named beside it: their tokens have the group only
// from the next time they sign in.
func pipeSDDL(group string, members []string) string {
	sddl := "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)"
	if group == "" {
		return sddl
	}
	for _, sid := range append([]string{group}, members...) {
		sddl += fmt.Sprintf("(A;;%#x;;;%s)", pipeClientRights, sid)
	}
	return sddl
}

type tokenGroup struct {
	sid        string
	attributes uint32
}

// tokenCaller counts enabled groups only: in an administrator's ordinary terminal
// Administrators is there to deny, not to grant.
func tokenCaller(user string, groups []tokenGroup) Caller {
	c := Caller{User: user}
	for _, g := range groups {
		if g.attributes&(groupEnabled|groupUseDenyOnly) == groupEnabled {
			c.Groups = append(c.Groups, g.sid)
		}
	}
	c.Admin = slices.Contains(c.Groups, sidAdministrators)
	return c
}
