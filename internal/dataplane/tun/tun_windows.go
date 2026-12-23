package tun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	wgtun "golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

const DefaultName = "thinkpol"

var ErrNoWintun = errors.New("tun: built without wintun.dll (make build-windows builds it in)")

// ipTimeout bounds the wait for Windows to bind IP to a new adapter.
const ipTimeout = 10 * time.Second

// Create makes the adapter afresh: Windows removes it when the device closes or
// the process dies.
func Create(name string, mtu int) (wgtun.Device, error) {
	if len(wintunDLL) == 0 {
		return nil, ErrNoWintun
	}
	if err := placeWintun(); err != nil {
		return nil, fmt.Errorf("tun: %w", err)
	}
	if err := checkName(name); err != nil {
		return nil, fmt.Errorf("tun: %w", err)
	}
	guid := netcfg.AdapterGUID(name)
	wgtun.WintunTunnelType = "thinkpol"
	d, err := wgtun.CreateTUNWithRequestedGUID(name, &guid, mtu)
	if err != nil {
		return nil, fmt.Errorf("tun: create %s: %w", name, winhost.Err("Wintun", err))
	}
	luid := winipcfg.LUID(d.(*wgtun.NativeTun).LUID())
	if err := setUp(luid); err != nil {
		return nil, errors.Join(fmt.Errorf("tun: set %s up: %w", name, err), d.Close())
	}
	a := &adapter{Device: d, categorySet: make(chan struct{})}
	ctx, stop := context.WithCancel(context.Background())
	a.stop = stop
	go func() {
		defer close(a.categorySet)
		makePrivate(ctx, name)
	}()
	return a, nil
}

type adapter struct {
	wgtun.Device
	stop        context.CancelFunc
	categorySet chan struct{}
}

func (a *adapter) Close() error {
	a.stop()
	<-a.categorySet
	return a.Device.Close()
}

// placeWintun writes the DLL next to the binary, from where Windows loads it
// first, unless the same one is there. Whoever else could change that folder
// would choose what runs as an administrator, so it is refused then.
func placeWintun() error {
	exe, err := os.Executable()
	if err != nil {
		return winhost.Err("GetModuleFileName", err)
	}
	dir, err := trusteddir.Open(filepath.Dir(exe))
	if err != nil {
		return fmt.Errorf("wintun.dll goes beside thinkpol.exe, which must sit in a folder only administrators can change (`thinkpol prepare` makes one): %w", err)
	}
	defer func() { _ = dir.Close() }()
	have, err := trusteddir.ReadFile(dir, "wintun.dll")
	if err == nil && bytes.Equal(have, wintunDLL) {
		return nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("wintun.dll beside thinkpol.exe: %w", err)
	}
	if err := trusteddir.WriteFile(dir, "wintun.dll", wintunDLL); err != nil {
		return fmt.Errorf("write wintun.dll beside thinkpol.exe: %w", err)
	}
	return nil
}

// checkName refuses a name another program's adapter has: Wintun would rename
// that one out of the way.
func checkName(name string) error {
	rows, err := winipcfg.GetIfTable2Ex(winipcfg.MibIfEntryNormal)
	if err != nil {
		return winhost.Err("GetIfTable2Ex", err)
	}
	for i := range rows {
		if strings.EqualFold(rows[i].Alias(), name) && rows[i].InterfaceGUID != netcfg.AdapterGUID(name) {
			return fmt.Errorf("another program's adapter is named %s (%s); rename it", name, rows[i].Description())
		}
	}
	return nil
}

// setUp readies the adapter for addresses. Its metric is
// the lowest, so a foreign route to a node's own address doesn't win, and no
// address on it waits for duplicate detection or makes Windows look for a
// router in the tunnel.
func setUp(luid winipcfg.LUID) error {
	if err := awaitIP(luid); err != nil {
		return err
	}
	for _, family := range []winipcfg.AddressFamily{windows.AF_INET, windows.AF_INET6} {
		err := netcfg.SetIPInterface(luid, family, func(r *winipcfg.MibIPInterfaceRow) {
			r.UseAutomaticMetric, r.Metric = false, 0
			r.DadTransmits = 0
			r.RouterDiscoveryBehavior = winipcfg.RouterDiscoveryDisabled
			r.ManagedAddressConfigurationSupported, r.OtherStatefulConfigurationSupported = false, false
		})
		if family == windows.AF_INET6 && errors.Is(err, windows.ERROR_NOT_FOUND) {
			continue // no IPv6 on this machine: netcfg says so where an address needs it
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// awaitIP waits for both families: Windows binds them a moment after the
// adapter is there. IPv6 may never come.
func awaitIP(luid winipcfg.LUID) error {
	changed := make(chan struct{}, 1)
	watch, err := winipcfg.RegisterInterfaceChangeCallback(func(_ winipcfg.MibNotificationType, r *winipcfg.MibIPInterfaceRow) {
		if r.InterfaceLUID != luid {
			return
		}
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	if err != nil {
		return winhost.Err("NotifyIpInterfaceChange", err)
	}
	defer func() { _ = watch.Unregister() }()
	timeout := time.NewTimer(ipTimeout)
	defer timeout.Stop()
	for {
		_, err4 := luid.IPInterface(windows.AF_INET)
		_, err6 := luid.IPInterface(windows.AF_INET6)
		if err4 == nil && err6 == nil {
			return nil
		}
		select {
		case <-changed:
		case <-timeout.C:
			if err4 != nil {
				return fmt.Errorf("no IPv4 on the new adapter after %v: %w", ipTimeout, winhost.Err("GetIpInterfaceEntry", err4))
			}
			return nil
		}
	}
}

// makePrivate has the Windows firewall treat the TUN's network as a home one:
// Windows calls it Public, and then a connection another node starts is dropped.
// Windows names the network some seconds after the adapter gets its addresses,
// and may call it Public once more then, so the script goes on until Private
// stays. It outlives a killed agent, so it finds the adapter by its GUID each time
// and ends when that has gone. A failure leaves the device working outwards.
func makePrivate(ctx context.Context, name string) {
	_, err := winhost.PowerShell(ctx, fmt.Sprintf(`
$end = (Get-Date).AddSeconds(90); $why = 'it went back to Public'; $held = 0; $seen = $false
while ((Get-Date) -lt $end) {
  try {
    $a = Get-NetAdapter | Where-Object InterfaceGuid -eq '%s'
    if ($a) {
      $seen = $true
      if ((Get-NetConnectionProfile -InterfaceIndex $a.ifIndex).NetworkCategory -eq 'Private') { $held++; if ($held -ge 4) { exit 0 } }
      else { $held = 0; Set-NetConnectionProfile -InterfaceIndex $a.ifIndex -NetworkCategory Private }
    } elseif ($seen) { [Console]::Error.WriteLine('the adapter has gone'); exit 1 } else { $why = 'Get-NetAdapter does not list the adapter' }
  } catch { $held = 0; $why = $_.Exception.Message }
  Start-Sleep -Seconds 2
}
[Console]::Error.WriteLine($why); exit 1`, netcfg.AdapterGUID(name)))
	switch {
	case ctx.Err() != nil:
	case err != nil:
		slog.Warn("the TUN's network isn't set to Private: the Windows firewall drops connections other nodes start to this one", "interface", name, "err", err)
	default:
		slog.Info("the TUN's network is set to Private", "interface", name)
	}
}
