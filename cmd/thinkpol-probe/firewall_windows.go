package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
)

// firewall is the probe's part of the Windows Filtering Platform: one provider and
// one sublayer, and the filters in it.
type firewall struct {
	// outlives keeps what it adds until cleanup or a restart; dies loses it when it
	// is closed or the process ends.
	outlives, dies *wf.Session
	program        string
	added          map[uint64]bool // the filters' run-time ids, which drop events name
}

const heaviest = 0xFFFF // the sublayer weight thinkpol's own will have

func objectID(n uint16) windows.GUID {
	return windows.GUID{Data1: 0x7470726f, Data2: 0x6265, Data3: 0x4b1d, Data4: [8]byte{0x9a, 0x41, 0x3c, 0x52, 0x8e, 0x17, byte(n >> 8), byte(n)}}
}

func filterID(slot int) wf.RuleID { return wf.RuleID(objectID(uint16(slot))) }

var (
	providerID = wf.ProviderID(objectID(0xFFFF))
	sublayerID = wf.SublayerID(objectID(0xFFFE))
)

func openFirewall() (*firewall, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	f := &firewall{added: map[uint64]bool{}}
	if f.program, err = wf.AppID(exe); err != nil {
		return nil, fmt.Errorf("this program's firewall name: %w", err)
	}
	if f.outlives, err = wf.New(&wf.Options{Name: probeName}); err != nil {
		return nil, fmt.Errorf("opening the firewall: %w", err)
	}
	if f.dies, err = wf.New(&wf.Options{Name: probeName + " (dynamic)", Dynamic: true}); err != nil {
		return nil, fmt.Errorf("opening the firewall, dynamic: %w", err)
	}
	if err := f.outlives.AddProvider(&wf.Provider{ID: providerID, Name: probeName}); err != nil && !isWFP(err, windows.FWP_E_ALREADY_EXISTS) {
		return nil, fmt.Errorf("adding a provider: %w", err)
	}
	err = f.outlives.AddSublayer(&wf.Sublayer{ID: sublayerID, Name: probeName, Provider: providerID, Weight: heaviest})
	if err != nil && !isWFP(err, windows.FWP_E_ALREADY_EXISTS) {
		return nil, fmt.Errorf("adding a sublayer: %w", err)
	}
	return f, nil
}

func isWFP(err error, codes ...windows.Handle) bool {
	var e windows.Errno
	if !errors.As(err, &e) {
		return false
	}
	for _, c := range codes {
		if uintptr(e) == uintptr(c) {
			return true
		}
	}
	return false
}

// add is the probe's only way to put a filter in the firewall.
func (fw *firewall) add(s *wf.Session, f filter) error {
	if err := f.check(s != fw.dies); err != nil {
		return fmt.Errorf("refused by the probe itself: %w", err)
	}
	conditions, err := fw.conditions(f)
	if err != nil {
		return err
	}
	r := &wf.Rule{
		ID: filterID(f.slot), Name: probeName, Provider: providerID, Sublayer: sublayerID,
		Layer: wf.LayerALEAuthConnectV4, Weight: f.weight, Action: wf.ActionPermit, Conditions: conditions,
	}
	if f.transport {
		r.Layer = wf.LayerOutboundTransportV4
	}
	if f.block {
		r.Action = wf.ActionBlock
	}
	if err := s.AddRule(r); err != nil {
		return fmt.Errorf("adding a filter: %w", err)
	}
	fw.added[r.KernelID] = true
	return nil
}

func (fw *firewall) conditions(f filter) ([]*wf.Match, error) {
	var c []*wf.Match
	is := func(field wf.FieldID, v any) { c = append(c, &wf.Match{Field: field, Op: wf.MatchTypeEqual, Value: v}) }
	if f.program {
		is(wf.FieldALEAppID, fw.program)
	}
	if f.dnsClient {
		sid, _, _, err := windows.LookupSID("", `NT SERVICE\Dnscache`)
		if err != nil {
			return nil, fmt.Errorf("the DNS client's identity: %w", err)
		}
		// CC is FWP_ACTRL_MATCH_FILTER: whom it is granted to, the filter matches.
		sd, err := windows.SecurityDescriptorFromString("O:SYG:SYD:(A;;CC;;;" + sid.String() + ")")
		if err != nil {
			return nil, err
		}
		is(wf.FieldALEUserID, sd)
	}
	if f.flow != nil {
		is(wf.FieldIPProtocol, f.flow.protocol)
		is(wf.FieldIPLocalPort, f.flow.localPort)
		is(wf.FieldIPRemotePort, f.flow.server.Port())
		is(wf.FieldIPRemoteAddress, f.flow.server.Addr())
	}
	for _, a := range f.to {
		is(wf.FieldIPRemoteAddress, a)
	}
	if f.exceptGroups {
		is(wf.FieldIPDestinationAddressType, uint8(1)) // NlatUnicast
		is(wf.FieldIPDestinationAddressType, uint8(4)) // NlatBroadcast
	}
	return c, nil
}

func (fw *firewall) remove(slots ...int) error {
	for _, s := range slots {
		if err := fw.outlives.DeleteRule(filterID(s)); err != nil && !isWFP(err, windows.FWP_E_FILTER_NOT_FOUND) {
			return fmt.Errorf("removing filter %d: %w", s, err)
		}
	}
	return nil
}

func (fw *firewall) transaction(change func() error) error {
	tx, err := fw.outlives.BeginTransaction()
	if err != nil {
		return fmt.Errorf("beginning a transaction: %w", err)
	}
	if err := change(); err != nil {
		return errors.Join(err, tx.Abort())
	}
	return tx.Commit()
}

// removeFirewall removes everything the probe can have put in the firewall, in any
// session of any of its processes.
func removeFirewall() error {
	s, err := wf.New(&wf.Options{Name: probeName + " (cleanup)"})
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	fw := &firewall{outlives: s}
	var steps []step
	for slot := range slots {
		steps = append(steps, step{"a filter", func() error { return fw.remove(slot) }})
	}
	steps = append(steps, step{"the sublayer", func() error {
		return unless(s.DeleteSublayer(sublayerID), windows.FWP_E_SUBLAYER_NOT_FOUND)
	}}, step{"the provider", func() error {
		return unless(s.DeleteProvider(providerID), windows.FWP_E_PROVIDER_NOT_FOUND)
	}})
	return undoAll(steps)
}

func unless(err error, code windows.Handle) error {
	if isWFP(err, code) {
		return nil
	}
	return err
}
