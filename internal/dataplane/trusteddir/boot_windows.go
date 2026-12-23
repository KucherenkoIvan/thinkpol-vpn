package trusteddir

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	bootKeyPath = `SOFTWARE\thinkpol\Boot`
	bootValue   = "Session"
)

// BootSession names this boot of the machine. "Shut down" with Fast Startup, which
// brings the same kernel back, doesn't change it.
func BootSession() (string, error) { return bootSession() }

var bootSession = sync.OnceValues(func() (string, error) {
	k := &registryBootKey{}
	defer func() { _ = k.key.Close() }()
	s, err := sessionOf(k)
	if err != nil {
		return "", fmt.Errorf(`boot session (HKLM\%s): %w`, bootKeyPath, err)
	}
	return s, nil
})

type registryBootKey struct{ key registry.Key }

func (k *registryBootKey) open() (err error) {
	k.key, err = createKey(registry.LOCAL_MACHINE, bootKeyPath, regOptionVolatile)
	return err
}

// volatile asks for a lasting subkey, which Windows refuses under a volatile key
// alone: nothing else tells what an existing key is.
func (k *registryBootKey) volatile() (bool, error) {
	const name = "lasting"
	sub, err := createKey(k.key, name, 0)
	if errors.Is(err, windows.ERROR_CHILD_MUST_BE_VOLATILE) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	_ = sub.Close()
	return false, registry.DeleteKey(k.key, name)
}

func (k *registryBootKey) session() (string, error) {
	s, _, err := k.key.GetStringValue(bootValue)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	return s, err
}

func (k *registryBootKey) setSession(s string) error { return k.key.SetStringValue(bootValue, s) }

func (k *registryBootKey) remove() error {
	_ = k.key.Close()
	return registry.DeleteKey(registry.LOCAL_MACHINE, bootKeyPath)
}

const regOptionVolatile = 1

var regCreateKeyEx = windows.NewLazySystemDLL("advapi32.dll").NewProc("RegCreateKeyExW")

// createKey is registry.CreateKey, which makes only lasting keys, with the option
// to choose.
func createKey(parent registry.Key, path string, option uint32) (registry.Key, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var h windows.Handle
	r, _, _ := regCreateKeyEx.Call(uintptr(parent), uintptr(unsafe.Pointer(name)), 0, 0, uintptr(option), registry.ALL_ACCESS, 0, uintptr(unsafe.Pointer(&h)), 0)
	if r != 0 {
		return 0, windows.Errno(r)
	}
	return registry.Key(h), nil
}
