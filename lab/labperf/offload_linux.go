package main

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The legacy ethtool commands (struct ethtool_value): one feature each,
// enough for ethtool -K's tso, gso, gro and sg without the strings set.
const (
	ethtoolGSG  = 0x18
	ethtoolSSG  = 0x19
	ethtoolGTSO = 0x1e
	ethtoolSTSO = 0x1f
	ethtoolGGSO = 0x23
	ethtoolSGSO = 0x24
	ethtoolGGRO = 0x2b
	ethtoolSGRO = 0x2c
)

type ethtoolValue struct{ cmd, data uint32 }

type ifreqPtr struct {
	name [unix.IFNAMSIZ]byte
	data unsafe.Pointer
	_    [16]byte
}

func ethtool(fd int, dev string, cmd, data uint32) (uint32, error) {
	v := ethtoolValue{cmd: cmd, data: data}
	var ifr ifreqPtr
	copy(ifr.name[:], dev)
	ifr.data = unsafe.Pointer(&v)
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCETHTOOL, uintptr(unsafe.Pointer(&ifr)))
	runtime.KeepAlive(&v)
	if errno != 0 {
		return 0, errno
	}
	return v.data, nil
}

// offload sets dev's tso, gso, gro and sg on or off (as ethtool -K), unless
// set is empty, and prints them.
func offload(dev, set string) error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	type feature struct {
		name     string
		get, put uint32
	}
	// sg first when turning on, last when turning off: tso needs it.
	fs := []feature{{"sg", ethtoolGSG, ethtoolSSG}, {"tso", ethtoolGTSO, ethtoolSTSO}, {"gso", ethtoolGGSO, ethtoolSGSO}, {"gro", ethtoolGGRO, ethtoolSGRO}}
	switch set {
	case "":
	case "on", "off":
		on, order := uint32(1), fs
		if set == "off" {
			on, order = 0, []feature{fs[1], fs[2], fs[3], fs[0]}
		}
		for _, f := range order {
			if _, err := ethtool(fd, dev, f.put, on); err != nil {
				return fmt.Errorf("%s %s: %w", f.name, set, err)
			}
		}
	default:
		return fmt.Errorf("offload: -set on|off, not %q", set)
	}
	fmt.Print("result")
	for _, f := range fs {
		v, err := ethtool(fd, dev, f.get, 0)
		if err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
		fmt.Printf(" %s=%d", f.name, v)
	}
	fmt.Println()
	return nil
}
