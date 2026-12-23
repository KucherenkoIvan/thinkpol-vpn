package dns

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

const (
	nameRules = `SYSTEM\CurrentControlSet\Services\Dnscache\Parameters\DnsPolicyConfig`
	// A fixed id of thinkpol's, no other program's.
	ownNameRule = nameRules + `\{3e9c5f1a-7d42-4c86-b0e7-5a1f08d6c2b4}`
	// Group Policy's own table: while the key is there, even with no rule in
	// it, Windows reads it alone.
	policyNameRules = `SOFTWARE\Policies\Microsoft\Windows NT\DNSClient\DnsPolicyConfig`
)

// The adapters' DNS servers, set by hand and by DHCP, are values under these.
var adapterSettings = []string{
	`SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces`,
	`SYSTEM\CurrentControlSet\Services\Tcpip6\Parameters\Interfaces`,
}

// SetSystem takes a Supplemental configuration alone.
func SetSystem(c SystemConfig) (System, error) {
	s, err := setWindowsDNS(osHost{}, c)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// RestoreSystem removes the rule of a node that died while connected.
func RestoreSystem() error { return osHost{}.removeRule() }

func SystemUpstreams(exclude []netip.Addr) ([]netip.Addr, error) {
	adapters, err := osHost{}.adapters()
	if err != nil {
		return nil, err
	}
	return adapterUpstreams(adapters, exclude), nil
}

type osHost struct{}

func (osHost) rule() (nameRule, error) {
	return readNameRule(ownNameRule)
}

func readNameRule(path string) (nameRule, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nameRule{}, nil
	}
	if err != nil {
		return nameRule{}, winhost.Err(`RegOpenKeyEx HKLM\`+path, err)
	}
	defer func() { _ = k.Close() }()
	// A value that isn't there or is of another type reads as zero, and the
	// rule as another one.
	var r nameRule
	version, _, _ := k.GetIntegerValue("Version")
	options, _, _ := k.GetIntegerValue("ConfigOptions")
	r.version, r.options = uint32(version), uint32(options)
	r.names, _, _ = k.GetStringsValue("Name")
	r.servers, _, _ = k.GetStringValue("GenericDNSServers")
	return r, nil
}

func (osHost) writeRule(r nameRule) error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, ownNameRule, registry.SET_VALUE)
	if err != nil {
		return winhost.Err(`RegCreateKeyEx HKLM\`+ownNameRule, err)
	}
	defer func() { _ = k.Close() }()
	set := func(name string, err error) error { return winhost.Err("RegSetValueEx "+name+" of the name rule", err) }
	return errors.Join(
		set("Version", k.SetDWordValue("Version", r.version)),
		set("Name", k.SetStringsValue("Name", r.names)),
		set("GenericDNSServers", k.SetStringValue("GenericDNSServers", r.servers)),
		set("ConfigOptions", k.SetDWordValue("ConfigOptions", r.options)),
		flushNames())
}

func (osHost) removeRule() error {
	err := registry.DeleteKey(registry.LOCAL_MACHINE, ownNameRule)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return winhost.Err(`RegDeleteKey HKLM\`+ownNameRule, err)
	}
	return flushNames()
}

// flushNames has the DNS client forget what it answered under the rules before.
func flushNames() error {
	path, err := winhost.Tool("ipconfig.exe")
	if err != nil {
		return err
	}
	if out, err := exec.Command(path, "/flushdns").CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", winhost.Err("ipconfig /flushdns", err), strings.Join(strings.Fields(string(out)), " "))
	}
	return nil
}

func (osHost) policyRules() (bool, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, policyNameRules, registry.READ)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, winhost.Err(`RegOpenKeyEx HKLM\`+policyNameRules, err)
	}
	_ = k.Close()
	return true, nil
}

func (osHost) adapters() ([]winAdapter, error) {
	all, err := winipcfg.GetAdaptersAddresses(windows.AF_UNSPEC, winipcfg.GAAFlagSkipUnicast|winipcfg.GAAFlagSkipAnycast|winipcfg.GAAFlagSkipMulticast)
	if err != nil {
		return nil, winhost.Err("GetAdaptersAddresses", err)
	}
	routes, err := winipcfg.GetIPForwardTable2(windows.AF_UNSPEC)
	if err != nil {
		return nil, winhost.Err("GetIpForwardTable2", err)
	}
	var out []winAdapter
	for _, a := range all {
		if a.OperStatus != winipcfg.IfOperStatusUp {
			continue
		}
		var w winAdapter
		for i := range routes {
			r := &routes[i]
			if r.InterfaceLUID != a.LUID || r.DestinationPrefix.PrefixLength != 0 {
				continue
			}
			metric := r.Metric + a.Ipv4Metric
			if r.DestinationPrefix.Prefix().Addr().Is6() {
				metric = r.Metric + a.Ipv6Metric
			}
			if !w.hasDefault || metric < w.metric {
				w.hasDefault, w.metric = true, metric
			}
		}
		for d := a.FirstDNSServerAddress; d != nil; d = d.Next {
			ip, ok := netip.AddrFromSlice(d.Address.IP())
			if !ok {
				continue
			}
			if ip.IsLinkLocalUnicast() && ip.Is6() {
				ip = ip.WithZone(strconv.Itoa(int(a.IPv6IfIndex)))
			}
			w.servers = append(w.servers, ip)
		}
		out = append(out, w)
	}
	return out, nil
}

// watch hears of servers from the registry: no call of Windows' says that an
// adapter's DNS servers changed.
func (osHost) watch(ctx context.Context) (<-chan struct{}, error) {
	changed := make(chan struct{}, 1)
	signal := func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	routes, err := winipcfg.RegisterRouteChangeCallback(func(_ winipcfg.MibNotificationType, r *winipcfg.MibIPforwardRow2) {
		if r.DestinationPrefix.PrefixLength == 0 {
			signal()
		}
	})
	if err != nil {
		return nil, winhost.Err("NotifyRouteChange2", err)
	}
	// Closed with it: a stop wakes the waits below.
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, errors.Join(winhost.Err("CreateEvent", err), winhost.Err("CancelMibChangeNotify2", routes.Unregister()))
	}
	var errs []error
	waits := make(chan struct{}, len(adapterSettings))
	running := 0
	for _, path := range adapterSettings {
		w, err := watchKey(path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		running++
		go func() {
			w.wait(stop, signal)
			waits <- struct{}{}
		}()
	}
	go func() {
		<-ctx.Done()
		// It waits for its callbacks and drops ours whatever Windows says.
		_ = routes.Unregister()
		_ = windows.SetEvent(stop)
		for range running {
			<-waits
		}
		_ = windows.CloseHandle(stop)
	}()
	return changed, errors.Join(errs...)
}

// keyWatch hears of changes under one registry key.
type keyWatch struct {
	key   registry.Key
	event windows.Handle
}

func watchKey(path string) (keyWatch, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.NOTIFY)
	if err != nil {
		return keyWatch{}, winhost.Err(`RegOpenKeyEx HKLM\`+path, err)
	}
	event, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		_ = k.Close()
		return keyWatch{}, winhost.Err("CreateEvent", err)
	}
	w := keyWatch{k, event}
	if err := w.arm(); err != nil {
		w.close()
		return keyWatch{}, winhost.Err(`RegNotifyChangeKeyValue HKLM\`+path, err)
	}
	return w, nil
}

// arm asks for the next change alone. Without THREAD_AGNOSTIC the request would
// end with the thread that made it, which Go may end at any time.
func (w keyWatch) arm() error {
	return windows.RegNotifyChangeKeyValue(windows.Handle(w.key), true,
		windows.REG_NOTIFY_CHANGE_NAME|windows.REG_NOTIFY_CHANGE_LAST_SET|windows.REG_NOTIFY_THREAD_AGNOSTIC, w.event, true)
}

func (w keyWatch) close() {
	_ = w.key.Close()
	_ = windows.CloseHandle(w.event)
}

// wait returns on stop, or when Windows takes no further request: the
// periodic check still reads the servers.
func (w keyWatch) wait(stop windows.Handle, signal func()) {
	defer w.close()
	for {
		got, err := windows.WaitForMultipleObjects([]windows.Handle{stop, w.event}, false, windows.INFINITE)
		if err != nil || got != windows.WAIT_OBJECT_0+1 {
			return
		}
		// Armed before the reader reads, so no change falls between.
		err = w.arm()
		signal()
		if err != nil {
			return
		}
	}
}
