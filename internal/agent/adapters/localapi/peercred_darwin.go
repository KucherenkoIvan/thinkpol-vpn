package localapi

import "golang.org/x/sys/unix"

// peerIDs reads LOCAL_PEERCRED: the uid and at most 16 groups, the effective one
// first.
func peerIDs(fd int) (uint32, []uint32, error) {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, nil, err
	}
	return cred.Uid, cred.Groups[:min(int(cred.Ngroups), len(cred.Groups))], nil
}
