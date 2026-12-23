package firewall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

const (
	guardName = "thinkpol leak guard"
	// guardSlots is how many filters the guard has names for. Every one is
	// removed by its name, so none outside them may ever be added.
	guardSlots = 64
	// heaviest: no other program's sublayer decides first, though one of the same
	// weight may.
	heaviest = 0xFFFF
)

func guardID(n uint16) windows.GUID {
	return windows.GUID{Data1: 0x7470766e, Data2: 0x6775, Data3: 0x4c0e, Data4: [8]byte{0xa7, 0x1d, 0x52, 0x9b, 0x03, 0xe6, byte(n >> 8), byte(n)}}
}

var (
	guardProvider = wf.ProviderID(guardID(0xFFFF))
	guardSublayer = wf.SublayerID(guardID(0xFFFE))
)

var wfpLayers = map[wfpLayer]wf.LayerID{
	connect4: wf.LayerALEAuthConnectV4, connect6: wf.LayerALEAuthConnectV6,
	accept4: wf.LayerALEAuthRecvAcceptV4, accept6: wf.LayerALEAuthRecvAcceptV6,
}

// IPv6Guard is the leak guard (see the package doc, "Windows"). It holds nothing
// itself: what it adds stays until Close, a restart of Windows or one of its
// firewall engine.
type IPv6Guard struct{}

var _ routetable.Guard = IPv6Guard{}

func NewIPv6Guard() IPv6Guard { return IPv6Guard{} }

// Apply puts the whole guard in anew each time, so it also mends what someone
// removed.
func (IPv6Guard) Apply(_ context.Context, e routetable.Exempt) error {
	agent, err := agentID()
	if err != nil {
		return err
	}
	dnsClient, err := dnsClientIdentity()
	if err != nil {
		return err
	}
	// Without the TUN nothing passes into it, and the error has it tried again.
	tun, tunErr := netcfg.AdapterLUID(e.TUN)
	var filters []*wf.Rule
	rules := wfpRules(e)
	for i, r := range rules {
		if r.tun && tunErr != nil {
			continue
		}
		for _, layer := range r.layers {
			f := &wf.Rule{
				ID: wf.RuleID(guardID(uint16(len(filters)))), Name: guardName + ": " + r.name, Provider: guardProvider, Sublayer: guardSublayer,
				Layer: wfpLayers[layer], Weight: uint64(len(rules) - i), Action: wf.ActionPermit, Conditions: r.conditions(agent, dnsClient, tun),
			}
			if r.block {
				f.Action = wf.ActionBlock
			}
			filters = append(filters, f)
		}
	}
	if len(filters) > guardSlots {
		return fmt.Errorf("firewall: the guard has %d filters, and names for %d", len(filters), guardSlots)
	}
	return errors.Join(tunErr, changeFirewall(func(s *wf.Session) error {
		if err := removeFilters(s); err != nil {
			return err
		}
		const there = windows.Errno(windows.FWP_E_ALREADY_EXISTS)
		if err := unless(there, s.AddProvider(&wf.Provider{ID: guardProvider, Name: guardName})); err != nil {
			return winhost.Err("FwpmProviderAdd0", err)
		}
		if err := unless(there, s.AddSublayer(&wf.Sublayer{ID: guardSublayer, Name: guardName, Provider: guardProvider, Weight: heaviest})); err != nil {
			return winhost.Err("FwpmSubLayerAdd0", err)
		}
		for _, f := range filters {
			if err := s.AddRule(f); err != nil {
				return winhost.Err(fmt.Sprintf("FwpmFilterAdd0 %q", f.Name), err)
			}
		}
		return nil
	}))
}

func (r wfpRule) conditions(agent string, dnsClient *windows.SECURITY_DESCRIPTOR, tun uint64) []*wf.Match {
	var c []*wf.Match
	is := func(field wf.FieldID, v any) { c = append(c, &wf.Match{Field: field, Op: wf.MatchTypeEqual, Value: v}) }
	if r.loopback {
		c = append(c, &wf.Match{Field: wf.FieldFlags, Op: wf.MatchTypeFlagsAllSet, Value: wf.ConditionFlagIsLoopback})
	}
	if r.agent {
		is(wf.FieldALEAppID, agent)
	}
	if r.dnsClient {
		is(wf.FieldALEUserID, dnsClient)
	}
	if r.tun {
		is(wf.FieldIPLocalInterface, tun)
	}
	if r.neighbours {
		is(wf.FieldIPProtocol, wf.IPProtoICMPV6)
		for typ := uint16(133); typ <= 137; typ++ {
			is(wf.FieldIPLocalPort, typ) // where Windows has an ICMP message's type
		}
	}
	for _, p := range r.ports {
		is(wf.FieldIPRemotePort, p)
	}
	for _, p := range r.to {
		is(wf.FieldIPRemoteAddress, p)
	}
	return c
}

// agentID is the running program's name in the firewall, asked for once: an update
// moves the file away under a running agent.
var agentID = sync.OnceValues(func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("firewall: this program's file: %w", err)
	}
	id, err := wf.AppID(exe)
	return id, winhost.Err("FwpmGetAppIdFromFileName0", err)
})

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

// changeFirewall makes every change of f's or none, and no packet meets half of
// them. The session is a passing one: what a static session adds stays.
func changeFirewall(f func(*wf.Session) error) error {
	s, err := wf.New(&wf.Options{Name: guardName})
	if err != nil {
		return winhost.Err("FwpmEngineOpen0", err)
	}
	defer func() { _ = s.Close() }()
	tx, err := s.BeginTransaction()
	if err != nil {
		return winhost.Err("FwpmTransactionBegin0", err)
	}
	defer func() { _ = tx.Abort() }()
	if err := f(s); err != nil {
		return err
	}
	return winhost.Err("FwpmTransactionCommit0", tx.Commit())
}

func removeFilters(s *wf.Session) error {
	for n := range uint16(guardSlots) {
		if err := unless(windows.Errno(windows.FWP_E_FILTER_NOT_FOUND), s.DeleteRule(wf.RuleID(guardID(n)))); err != nil {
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

// Watch: the Enforcer's regular re-apply is what mends the guard.
func (IPv6Guard) Watch(context.Context) (<-chan struct{}, error) { return nil, errors.ErrUnsupported }

// Close removes the guard of a dead run too.
func (IPv6Guard) Close() error {
	return changeFirewall(func(s *wf.Session) error {
		if err := removeFilters(s); err != nil {
			return err
		}
		if err := unless(windows.Errno(windows.FWP_E_SUBLAYER_NOT_FOUND), s.DeleteSublayer(guardSublayer)); err != nil {
			return winhost.Err("FwpmSubLayerDeleteByKey0", err)
		}
		return winhost.Err("FwpmProviderDeleteByKey0", unless(windows.Errno(windows.FWP_E_PROVIDER_NOT_FOUND), s.DeleteProvider(guardProvider)))
	})
}
