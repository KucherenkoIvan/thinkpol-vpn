package winhost

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	netapi32             = windows.NewLazySystemDLL("netapi32.dll")
	localGroupGetMembers = netapi32.NewProc("NetLocalGroupGetMembers")
	localGroupAddMembers = netapi32.NewProc("NetLocalGroupAddMembers")
)

// GroupMembers are the SIDs of who is in a local group now. A user's token has the
// groups of when they signed in.
func GroupMembers(group string) ([]string, error) {
	const everything = 0xffffffff // MAX_PREFERRED_LENGTH
	name, err := windows.UTF16PtrFromString(group)
	if err != nil {
		return nil, err
	}
	var buf *byte
	var n, all uint32
	// Level 0: an array of pointers to SIDs.
	code, _, _ := localGroupGetMembers.Call(0, uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&buf)),
		everything, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&all)), 0)
	if buf != nil {
		defer func() { _ = windows.NetApiBufferFree(buf) }()
	}
	if code != 0 {
		return nil, Err("NetLocalGroupGetMembers", windows.Errno(code))
	}
	sids := make([]string, 0, n)
	for _, sid := range unsafe.Slice((**windows.SID)(unsafe.Pointer(buf)), n) {
		sids = append(sids, sid.String())
	}
	return sids, nil
}

// AddToGroup puts a user in a local group; one who is in it stays.
func AddToGroup(group, sid string) error {
	name, err := windows.UTF16PtrFromString(group)
	if err != nil {
		return err
	}
	user, err := windows.StringToSid(sid)
	if err != nil {
		return err
	}
	code, _, _ := localGroupAddMembers.Call(0, uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&user)), 1)
	if err := windows.Errno(code); code != 0 && !errors.Is(err, windows.ERROR_MEMBER_IN_ALIAS) {
		return Err("NetLocalGroupAddMembers", err)
	}
	return nil
}
