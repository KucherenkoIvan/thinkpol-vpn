package firewall

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

// letInRule is what LetIn finds its rule by, a dead run's too.
const letInRule = "thinkpol: devices of the space"

const (
	errNoSuchRule      = windows.Errno(0x80070002)
	errFirewallStopped = windows.Errno(0x800706D9) // its service, MpsSvc
)

// LetIn has one rule in Windows' firewall let in what e says, in place of the last call's
// or a dead run's; nil leaves none. A rule that blocks a program still wins.
func LetIn(e *MayEnter) error {
	runtime.LockOSThread() // COM is set up by thread
	defer runtime.UnlockOSThread()
	if err := unless(windows.Errno(windows.S_FALSE), windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)); err != nil {
		return winhost.Err("CoInitializeEx", err)
	}
	defer windows.CoUninitialize()
	err := letIn(e)
	if e == nil {
		return unless(errFirewallStopped, err) // it lets nobody in or keeps them out; the next call finds the rule
	}
	return err
}

func letIn(e *MayEnter) error {
	policy, err := newCOM("{E2B3C97F-6AE1-41AC-817A-F6F92166D7DD}", "{98325047-C671-4174-8D81-DEFCD3F03186}") // NetFwPolicy2
	if err != nil {
		return err
	}
	defer policy.release()
	var rules *comObject
	if err := policy.call("INetFwPolicy2.get_Rules", 18, uintptr(unsafe.Pointer(&rules))); err != nil {
		return err
	}
	defer rules.release()
	if err := removeLetIn(rules); err != nil || e == nil {
		return err
	}
	return addLetIn(rules, *e)
}

// removeLetIn removes every rule of the name: Windows takes two alike.
func removeLetIn(rules *comObject) error {
	return withText(letInRule, func(name uintptr) error {
		for range 100 {
			var found *comObject
			if err := rules.call("INetFwRules.Item", 10, name, uintptr(unsafe.Pointer(&found))); err != nil {
				return unless(errNoSuchRule, err)
			}
			found.release()
			if err := rules.call("INetFwRules.Remove", 9, name); err != nil {
				return err
			}
		}
		return fmt.Errorf("firewall: Windows keeps the rule %q", letInRule)
	})
}

func addLetIn(rules *comObject, e MayEnter) error {
	if len(e.From) == 0 {
		return errors.New("firewall: nobody to let in") // to Windows, no address is every address
	}
	from := make([]string, len(e.From))
	for i, p := range e.From {
		from[i] = p.String()
	}
	rule, err := newCOM("{2C5BC43E-3369-4C33-AB0C-BE9469677AF4}", "{AF230D27-BABA-4E42-ACED-F524F22CFCE2}") // NetFwRule
	if err != nil {
		return err
	}
	defer rule.release()
	type property struct {
		name   string
		method int
		value  any
	}
	const tcp, anyProtocol, in, allow, everyProfile, yes = 6, 256, 1, 1, 0x7fffffff, 0xffff
	set := []property{
		{"Name", 8, letInRule},
		{"Description", 10, "Made by thinkpol while it is connected, and removed when it disconnects."},
		{"RemoteAddresses", 24, strings.Join(from, ",")},
		{"Direction", 28, in}, {"Enabled", 34, yes}, {"Profiles", 38, everyProfile}, {"Action", 42, allow},
	}
	if e.Port == 0 {
		set = append(set, property{"Protocol", 16, anyProtocol})
	} else {
		exe, err := os.Executable()
		if err != nil {
			return winhost.Err("GetModuleFileName", err)
		}
		// Windows refuses a port before the protocol.
		set = append(set, property{"ApplicationName", 12, exe}, property{"Protocol", 16, tcp}, property{"LocalPorts", 18, strconv.Itoa(int(e.Port))})
	}
	for _, p := range set {
		if err := rule.put(p.name, p.method, p.value); err != nil {
			return err
		}
	}
	if err := rule.putAdapter(e.TUN); err != nil {
		return err
	}
	return rules.call("INetFwRules.Add", 8, uintptr(unsafe.Pointer(rule)))
}

// comObject starts with the address of its interface's methods, which are called by their
// place in netfw.h.
type comObject struct{ methods *[64]uintptr }

var (
	coCreateInstance      = windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")
	oleaut32              = windows.NewLazySystemDLL("oleaut32.dll")
	sysAllocString        = oleaut32.NewProc("SysAllocString")
	sysFreeString         = oleaut32.NewProc("SysFreeString")
	safeArrayCreateVector = oleaut32.NewProc("SafeArrayCreateVector")
	safeArrayPutElement   = oleaut32.NewProc("SafeArrayPutElement")
	safeArrayDestroy      = oleaut32.NewProc("SafeArrayDestroy")
)

func newCOM(class, iface string) (*comObject, error) {
	c, _ := windows.GUIDFromString(class)
	i, _ := windows.GUIDFromString(iface)
	const inProcess = 1 // CLSCTX_INPROC_SERVER
	var o *comObject
	code, _, _ := coCreateInstance.Call(uintptr(unsafe.Pointer(&c)), 0, inProcess, uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&o)))
	return o, hresult("CoCreateInstance "+class, code)
}

//go:uintptrescapes
func (o *comObject) call(name string, method int, args ...uintptr) error {
	code, _, _ := syscall.SyscallN(o.methods[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return hresult(name, code)
}

func (o *comObject) release() { _, _, _ = syscall.SyscallN(o.methods[2], uintptr(unsafe.Pointer(o))) }

// put takes an int or a string.
func (o *comObject) put(name string, method int, value any) error {
	if n, ok := value.(int); ok {
		return o.call("INetFwRule.put_"+name, method, uintptr(n))
	}
	return withText(value.(string), func(s uintptr) error { return o.call("INetFwRule.put_"+name, method, s) })
}

// variant is a 64-bit Windows' VARIANT, which is passed by its address.
type variant struct {
	kind  uint16
	_     [3]uint16
	value uintptr
	_     uintptr
}

// putAdapter has the rule hold on that adapter alone.
func (o *comObject) putAdapter(name string) error {
	const text, anything, array = 8, 12, 0x2000 // VT_BSTR, VT_VARIANT, VT_ARRAY
	list, _, _ := safeArrayCreateVector.Call(anything, 0, 1)
	if list == 0 {
		return winhost.Err("SafeArrayCreateVector", windows.ERROR_OUTOFMEMORY)
	}
	defer func() { _, _, _ = safeArrayDestroy.Call(list) }()
	if err := withText(name, func(s uintptr) error {
		first, item := int32(0), variant{kind: text, value: s}
		code, _, _ := safeArrayPutElement.Call(list, uintptr(unsafe.Pointer(&first)), uintptr(unsafe.Pointer(&item))) // copies it
		return hresult("SafeArrayPutElement", code)
	}); err != nil {
		return err
	}
	all := variant{kind: array | anything, value: list}
	return o.call("INetFwRule.put_Interfaces", 30, uintptr(unsafe.Pointer(&all)))
}

func hresult(call string, code uintptr) error {
	if int32(code) >= 0 {
		return nil
	}
	return winhost.Err(call, windows.Errno(uint32(code)))
}

// withText lends do a string in COM's own memory, a BSTR.
func withText(s string, do func(uintptr) error) error {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return err
	}
	b, _, _ := sysAllocString.Call(uintptr(unsafe.Pointer(p)))
	if b == 0 {
		return winhost.Err("SysAllocString", windows.ERROR_OUTOFMEMORY)
	}
	defer func() { _, _, _ = sysFreeString.Call(b) }()
	return do(b)
}
