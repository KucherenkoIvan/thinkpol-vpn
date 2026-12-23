package localapi

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/unix"
)

// peerIDs reads SO_PEERCRED and SO_PEERGROUPS: the uid and every group, the
// effective one first.
func peerIDs(fd int) (uint32, []uint32, error) {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0, nil, err
	}
	groups, err := peerGroups(fd)
	// Before Linux 4.13 there is no SO_PEERGROUPS: the effective gid only.
	if err != nil && !errors.Is(err, unix.ENOPROTOOPT) {
		return 0, nil, err
	}
	return cred.Uid, append([]uint32{cred.Gid}, groups...), nil
}

// peerGroups is SO_PEERGROUPS, which x/sys has no helper for; ERANGE says how big
// the buffer must be.
func peerGroups(fd int) ([]uint32, error) {
	buf := make([]uint32, 32)
	for {
		size := uint32(len(buf) * 4)
		_, _, errno := unix.Syscall6(unix.SYS_GETSOCKOPT, uintptr(fd), unix.SOL_SOCKET, unix.SO_PEERGROUPS,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0)
		switch {
		case errno == unix.ERANGE && int(size/4) > len(buf):
			buf = make([]uint32, size/4)
			continue
		case errno != 0:
			return nil, errno
		}
		return buf[:size/4], nil
	}
}
