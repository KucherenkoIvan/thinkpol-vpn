package winhost

import (
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const regOptionVolatile = 1

var regCreateKeyEx = windows.NewLazySystemDLL("advapi32.dll").NewProc("RegCreateKeyExW")

// CreateKey is registry.CreateKey, which makes only lasting keys, with the choice
// of a volatile one: gone when Windows restarts. An existing key stays what it is.
func CreateKey(parent registry.Key, path string, volatile bool) (registry.Key, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var option uintptr
	if volatile {
		option = regOptionVolatile
	}
	var h windows.Handle
	r, _, _ := regCreateKeyEx.Call(uintptr(parent), uintptr(unsafe.Pointer(name)), 0, 0, option, registry.ALL_ACCESS, 0, uintptr(unsafe.Pointer(&h)), 0)
	if r != 0 {
		return 0, windows.Errno(r)
	}
	return registry.Key(h), nil
}
