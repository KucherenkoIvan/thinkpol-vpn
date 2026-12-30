package firewall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

// heaviest: no other program's sublayer decides first, though one of the same weight
// may.
const heaviest = 0xFFFF

// filterSet is all that one owner has in Windows' firewall: a provider, a sublayer
// and filters, each with a GUID of the owner's.
type filterSet struct {
	name string
	id   uint16
}

var (
	guardSet      = filterSet{"thinkpol leak guard", 0x6775}
	killSwitchSet = filterSet{"thinkpol kill switch", 0x6b73}
)

// guid of n is a filter's below wfpSlots.
func (f filterSet) guid(n uint16) windows.GUID {
	return windows.GUID{Data1: 0x7470766e, Data2: f.id, Data3: 0x4c0e, Data4: [8]byte{0xa7, 0x1d, 0x52, 0x9b, 0x03, 0xe6, byte(n >> 8), byte(n)}}
}

func (f filterSet) provider() wf.ProviderID { return wf.ProviderID(f.guid(0xFFFF)) }
func (f filterSet) sublayer() wf.SublayerID { return wf.SublayerID(f.guid(0xFFFE)) }

var wfpLayers = map[wfpLayer]wf.LayerID{
	connect4: wf.LayerALEAuthConnectV4, connect6: wf.LayerALEAuthConnectV6,
	accept4: wf.LayerALEAuthRecvAcceptV4, accept6: wf.LayerALEAuthRecvAcceptV6,
	forward4: wf.LayerIPForwardV4, forward6: wf.LayerIPForwardV6,
}

// IPv6Guard is the leak guard (see the package doc, "Windows"). It holds nothing
// itself: what it adds stays until Close, a restart of Windows or one of its
// firewall engine.
type IPv6Guard struct{}

var _ routetable.Guard = IPv6Guard{}

func NewIPv6Guard() IPv6Guard { return IPv6Guard{} }

// Apply: without the TUN nothing passes into it, and the error has it tried again.
func (IPv6Guard) Apply(_ context.Context, e routetable.Exempt) error {
	tuns, tunErr := findTUNs(e.TUN, e.SitesTUN)
	if tunErr != nil {
		e.TUN = ""
	}
	return errors.Join(tunErr, guardSet.apply(guardFilters(e), tuns))
}

// Watch: the Enforcer's regular re-apply is what mends the guard.
func (IPv6Guard) Watch(context.Context) (<-chan struct{}, error) { return nil, errors.ErrUnsupported }

// Close removes the guard of a dead run too.
func (IPv6Guard) Close() error { return guardSet.remove() }

const KillSwitchPlace = "its sublayer of the Windows Filtering Platform"

// KillSwitch lets nothing out but KillSwitchRules (see the package doc, "The kill
// switch"). Like the guard it holds nothing itself.
type KillSwitch struct{}

func NewKillSwitch() KillSwitch { return KillSwitch{} }

func (KillSwitch) Apply(_ context.Context, r KillSwitchRules) error {
	var tuns []adapter
	var tunErr error
	if r.TUN != "" {
		if tuns, tunErr = findTUNs(r.TUN, r.SitesTUN); tunErr != nil {
			r.TUN = ""
		}
	}
	if err := killSwitchSet.apply(killSwitchFilters(r), tuns); err != nil {
		return err
	}
	if tunErr != nil {
		return fmt.Errorf("%w nothing passes into the tunnel: %w", ErrKillSwitchInPlace, tunErr)
	}
	return nil
}

// Close removes the kill switch of a dead run too.
func (KillSwitch) Close() error { return killSwitchSet.remove() }

// adapter is one by the two numbers Windows' firewall knows it by.
type adapter struct {
	luid  uint64
	index uint32
}

// findTUNs fails unless each is there. Sites is empty for none.
func findTUNs(tun, sites string) (out []adapter, err error) {
	names := []string{tun, sites}
	if sites == "" {
		names = names[:1]
	}
	for _, name := range names {
		luid, err := netcfg.AdapterLUID(name)
		if err != nil {
			return nil, err
		}
		row, err := winipcfg.LUID(luid).Interface()
		if err != nil {
			return nil, winhost.Err("GetIfEntry2", err)
		}
		out = append(out, adapter{luid, row.InterfaceIndex})
	}
	return out, nil
}

// apply puts the whole set in anew each time, so it also mends what someone removed.
func (f filterSet) apply(rules []wfpRule, tuns []adapter) error {
	agent, err := agentID()
	if err != nil {
		return err
	}
	dnsClient, err := dnsClientIdentity()
	if err != nil {
		return err
	}
	var filters []*wf.Rule
	for i, r := range rules {
		for _, layer := range r.layers {
			filter := &wf.Rule{
				ID: wf.RuleID(f.guid(uint16(len(filters)))), Name: f.name + ": " + r.name, Provider: f.provider(), Sublayer: f.sublayer(),
				Layer: wfpLayers[layer], Weight: uint64(len(rules) - i), Action: wf.ActionPermit,
				Conditions: r.conditions(slices.Contains(forwardLayers, layer), agent, dnsClient, tuns),
			}
			if r.block {
				filter.Action = wf.ActionBlock
			}
			filters = append(filters, filter)
		}
	}
	if len(filters) > wfpSlots {
		return fmt.Errorf("firewall: the %s has %d filters, and names for %d", f.name, len(filters), wfpSlots)
	}
	return f.change(func(s *wf.Session) error {
		if err := f.removeFilters(s); err != nil {
			return err
		}
		const there = windows.Errno(windows.FWP_E_ALREADY_EXISTS)
		if err := unless(there, s.AddProvider(&wf.Provider{ID: f.provider(), Name: f.name})); err != nil {
			return winhost.Err("FwpmProviderAdd0", err)
		}
		if err := unless(there, s.AddSublayer(&wf.Sublayer{ID: f.sublayer(), Name: f.name, Provider: f.provider(), Weight: heaviest})); err != nil {
			return winhost.Err("FwpmSubLayerAdd0", err)
		}
		for _, filter := range filters {
			if err := s.AddRule(filter); err != nil {
				return winhost.Err(fmt.Sprintf("FwpmFilterAdd0 %q", filter.Name), err)
			}
		}
		return nil
	})
}

func (r wfpRule) conditions(forwarded bool, agent string, dnsClient *windows.SECURITY_DESCRIPTOR, tuns []adapter) []*wf.Match {
	throughField, toField := wf.FieldIPLocalInterface, wf.FieldIPRemoteAddress
	if forwarded {
		throughField, toField = wf.FieldIPForwardInterface, wf.FieldIPDestinationAddress
	}
	var c []*wf.Match
	is := func(field wf.FieldID, v any) { c = append(c, &wf.Match{Field: field, Op: wf.MatchTypeEqual, Value: v}) }
	if r.loopback {
		c = append(c, &wf.Match{Field: wf.FieldFlags, Op: wf.MatchTypeFlagsAllSet, Value: wf.ConditionFlagIsLoopback})
	}
	if r.agent {
		is(wf.FieldALEAppID, agent)
	}
	if r.system {
		is(wf.FieldALEAppID, "System")
	}
	if r.dnsClient {
		is(wf.FieldALEUserID, dnsClient)
	}
	for _, tun := range tuns { // any of them will do
		if r.tun {
			is(throughField, tun.luid)
		}
		if r.fromTUN {
			is(wf.FieldSourceInterfaceIndex, tun.index)
		}
	}
	if r.icmp6 != nil {
		is(wf.FieldIPProtocol, wf.IPProtoICMPV6)
	}
	for _, typ := range r.icmp6 {
		is(wf.FieldIPLocalPort, typ) // where Windows has an ICMP message's type
	}
	if r.proto != 0 {
		is(wf.FieldIPProtocol, wf.IPProto(r.proto))
	}
	if r.localPort != 0 {
		is(wf.FieldIPLocalPort, r.localPort)
	}
	for _, p := range r.ports {
		is(wf.FieldIPRemotePort, p)
	}
	for _, p := range r.to {
		is(toField, p)
	}
	for _, p := range r.from {
		is(wf.FieldIPSourceAddress, p)
	}
	return c
}

// agentID is the running program's name in the firewall: its path, which an update
// keeps.
func agentID() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("firewall: this program's file: %w", err)
	}
	id, err := wf.AppID(exe)
	return id, winhost.Err("FwpmGetAppIdFromFileName0", err)
}

// dnsClientIdentity is a security descriptor that the service alone is granted
// FWP_ACTRL_MATCH_FILTER (CC) by, which is how a filter names a service.
func dnsClientIdentity() (*windows.SECURITY_DESCRIPTOR, error) {
	const service = `NT SERVICE\Dnscache`
	sid, _, _, err := windows.LookupSID("", service)
	if err != nil {
		return nil, winhost.Err("LookupAccountName "+service, err)
	}
	sd, err := windows.SecurityDescriptorFromString("O:SYG:SYD:(A;;CC;;;" + sid.String() + ")")
	return sd, winhost.Err("ConvertStringSecurityDescriptorToSecurityDescriptor", err)
}

// change makes every change of do's or none, and no packet meets half of them. The
// session is a passing one: what a static session adds stays.
func (f filterSet) change(do func(*wf.Session) error) error {
	s, err := wf.New(&wf.Options{Name: f.name})
	if err != nil {
		return winhost.Err("FwpmEngineOpen0", err)
	}
	defer func() { _ = s.Close() }()
	tx, err := s.BeginTransaction()
	if err != nil {
		return winhost.Err("FwpmTransactionBegin0", err)
	}
	defer func() { _ = tx.Abort() }()
	if err := do(s); err != nil {
		return err
	}
	return winhost.Err("FwpmTransactionCommit0", tx.Commit())
}

func (f filterSet) removeFilters(s *wf.Session) error {
	for n := range uint16(wfpSlots) {
		if err := unless(windows.Errno(windows.FWP_E_FILTER_NOT_FOUND), s.DeleteRule(wf.RuleID(f.guid(n)))); err != nil {
			return winhost.Err("FwpmFilterDeleteByKey0", err)
		}
	}
	return nil
}

func unless(expected windows.Errno, err error) error {
	if errors.Is(err, expected) {
		return nil
	}
	return err
}

func (f filterSet) remove() error {
	return f.change(func(s *wf.Session) error {
		if err := f.removeFilters(s); err != nil {
			return err
		}
		if err := unless(windows.Errno(windows.FWP_E_SUBLAYER_NOT_FOUND), s.DeleteSublayer(f.sublayer())); err != nil {
			return winhost.Err("FwpmSubLayerDeleteByKey0", err)
		}
		return winhost.Err("FwpmProviderDeleteByKey0", unless(windows.Errno(windows.FWP_E_PROVIDER_NOT_FOUND), s.DeleteProvider(f.provider())))
	})
}
