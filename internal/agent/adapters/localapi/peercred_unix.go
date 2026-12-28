//go:build unix

package localapi

import (
	"errors"
	"net"
	"strconv"
)

// callerOf reads the credentials the kernel recorded when the client connected.
func callerOf(conn net.Conn) (Caller, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return Caller{}, errors.New("not a Unix socket connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return Caller{}, err
	}
	var uid uint32
	var gids []uint32
	var opErr error
	if err := raw.Control(func(fd uintptr) { uid, gids, opErr = peerIDs(int(fd)) }); err != nil {
		return Caller{}, err
	}
	if opErr != nil {
		return Caller{}, opErr
	}
	c := Caller{Admin: uid == 0, User: id(uid)}
	for _, gid := range gids {
		c.Groups = append(c.Groups, id(gid))
	}
	return c, nil
}

func id(n uint32) string { return strconv.FormatUint(uint64(n), 10) }

// systemMembers is Windows', where a caller's groups are those of its last sign-in.
func systemMembers(string) Members { return nil }
