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
	// A key under a volatile one must be volatile too, and other programs' rules
	// needn't be.
	parent, _, err := registry.CreateKey(registry.LOCAL_MACHINE, nameRules, registry.QUERY_VALUE)
	if err != nil {
		return winhost.Err(`RegCreateKeyEx HKLM\`+nameRules, err)
	}
	_ = parent.Close()
	// Gone at a restart of Windows, whose first minutes, or longer if thinkpol no
	// longer starts, would otherwise have no names.
	k, err := winhost.CreateKey(registry.LOCAL_MACHINE, ownNameRule, true)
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

// watch hears of a change of network. No call of Windows' says that an adapter's
// DNS servers changed: the periodic check finds that.
func (osHost) watch(ctx context.Context) (<-chan struct{}, error) {
	changed := make(chan struct{}, 1)
	routes, err := winipcfg.RegisterRouteChangeCallback(func(_ winipcfg.MibNotificationType, r *winipcfg.MibIPforwardRow2) {
		if r.DestinationPrefix.PrefixLength != 0 {
			return
		}
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	if err != nil {
		return nil, winhost.Err("NotifyRouteChange2", err)
	}
	context.AfterFunc(ctx, func() { _ = routes.Unregister() })
	return changed, nil
}
