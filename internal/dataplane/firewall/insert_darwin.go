package firewall

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

const pfDevice = "/dev/pf"

// pfiocRule is XNU's struct pfioc_rule (bsd/net/pfvar.h, a private header, the
// same from macOS 11 to 26). A zero pf_rule is a pass that matches every packet,
// and with an anchor to call, that call. A kernel whose struct has another size
// has another request number, and refuses this one.
type pfiocRule struct {
	_          [4]uint32  // action, ticket, pool_ticket, nr
	_          [1024]byte // anchor: "" is the main ruleset
	anchorCall [1024]byte
	_          [130]uint64 // struct pf_rule
}

// diocInsertRule is DIOCINSERTRULE, _IOWR('D', 27, struct pfioc_rule): under
// pf's lock, one rule goes in after those of its priority (pfctl's all have
// the same). Other software's rules, tables and states stay.
const diocInsertRule = 0xc0000000 | unsafe.Sizeof(pfiocRule{})<<16 | 'D'<<8 | 27

func (execPfctl) insertHook() error {
	f, err := os.OpenFile(pfDevice, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("firewall: %w", err)
	}
	defer func() { _ = f.Close() }()
	var r pfiocRule
	copy(r.anchorCall[:], appleAnchor+"/*")
	//nolint:staticcheck // SYS_IOCTL: x/sys has no wrapper for this request
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), diocInsertRule, uintptr(unsafe.Pointer(&r))); errno != 0 {
		return fmt.Errorf("firewall: DIOCINSERTRULE: %w", errno)
	}
	return nil
}
