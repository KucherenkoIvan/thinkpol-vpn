package agent

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"runtime"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// KillSwitch is the host's kill switch (firewall.KillSwitch: an nftables
// table on Linux, a pf anchor on macOS): Apply puts rules in place,
// replacing what any run left; Close removes it, whichever run put it
// there. What it leaves in place outlives the process.
type KillSwitch interface {
	Apply(ctx context.Context, r firewall.KillSwitchRules) error
	Close() error
}

// KillSwitchStatus is a device's kill switch as Status reports it.
type KillSwitchStatus struct {
	// On and AllowLAN are the toggles in effect: the device file's, else
	// the node's defaults.
	On, AllowLAN bool
	// Active: the rules are meant to be in place now (On, or the crash
	// posture while the connection is meant up).
	Active bool
	// Enforced: the host holds what is meant (in place, or rightly not);
	// Error says why not.
	Enforced bool
	Error    KillSwitchError
}

// KillSwitchError is why a kill switch isn't enforced, a code the local
// API passes on.
type KillSwitchError string

const (
	// KillSwitchApplyFailed: putting it in place failed, or it is in
	// place but not whole (firewall.ErrKillSwitchInPlace: on macOS pf
	// skips an interface, which the log names); retried.
	KillSwitchApplyFailed KillSwitchError = "apply_failed"
	// KillSwitchRemoveFailed: removing it failed; retried.
	KillSwitchRemoveFailed KillSwitchError = "remove_failed"
	// KillSwitchUnsupported: the OS can't hold it.
	KillSwitchUnsupported KillSwitchError = "unsupported"
	// KillSwitchNotApplied: the node hasn't put it as meant yet (it
	// hasn't started, or waits as a server's section in device mode,
	// leaving the host as it is).
	KillSwitchNotApplied KillSwitchError = "not_applied"
	// KillSwitchOverlayRoutes: it is on (the device file's toggle), but
	// the node routes the overlay alone (Config.RouteScope "overlay"),
	// where it is never applied: it would refuse everything outside the
	// overlay.
	KillSwitchOverlayRoutes KillSwitchError = "overlay_routes"
)

// killSwitchReapply is how often the kill switch in place is applied
// again: a re-apply checks it is whole and puts back what someone
// removed of its own table or anchor (`nft flush ruleset`, a flush of
// its anchor), and on Linux renews the direct destinations
// (firewall.DirectTimeout). On macOS a flush of the main ruleset
// (`pfctl -F all`, a pf.conf loaded without `anchor "com.apple/*"`)
// removes Apple's hook, under which the anchor is evaluated at all:
// that isn't repaired here (the agent doesn't reload /etc/pf.conf), and
// the kill switch stays not enforced until the hook is back.
const killSwitchReapply = 10 * time.Second

// directTimeout is the direct destinations' timeout for a re-apply period
// of every: as many periods as firewall.DirectTimeout is of
// killSwitchReapply (three), so firewall.DirectTimeout itself by default.
func directTimeout(every time.Duration) time.Duration {
	return every * (firewall.DirectTimeout / killSwitchReapply)
}

// directTimeoutSetter is a kill switch whose direct destinations' timeout
// can be set (firewall.KillSwitch).
type directTimeoutSetter interface {
	SetDirectTimeout(time.Duration)
}

// killSwitchStopTimeout bounds the last apply as the node returns, its
// own context done: a hung pfctl mustn't hold the stop.
const killSwitchStopTimeout = 10 * time.Second

// KillSwitchStopNote is what the agent warns as it stops with the kill
// switch in place (the toggle, or the crash posture while meant up), and
// what the kill-switch command's help says: a stop leaves it, as a crash
// does (docs/design/security.md, "A stop is not a disconnect").
const KillSwitchStopNote = "a stop leaves the kill switch in place, as a crash does: only the entries (and the LAN with allow-LAN) are reachable until the agent runs again; to stop with traffic going direct, run `thinkpol kill-switch off` and `thinkpol disconnect` first; once it is stopped or dead, `sudo thinkpol rollback` removes it"

// warnLeftInPlace warns, as the node returns, when it leaves the kill
// switch in place, applied without error or not.
func (k *killSwitchKeeper) warnLeftInPlace() {
	if k.inPlace {
		k.log.Warn("the agent stops; " + KillSwitchStopNote)
	}
}

// crashPresets are the presets whose devices fail closed after a crash
// with the kill switch off (PRD D4, "Crash posture").
var crashPresets = []rules.Preset{rules.PresetEverything, rules.PresetAllButDomestic}

// killSwitchSettings are what decides the kill switch, but for the
// connection.
type killSwitchSettings struct {
	on, allowLAN, failClosed bool
	preset                   rules.Preset
	// routeScope is the node's (Config.RouteScope): with
	// RouteScopeOverlay the kill switch is never meant, the crash
	// posture included.
	routeScope routetable.RouteScope
	// marked: the links' sockets pass the kill switch by their mark
	// (Linux), before its DNS refusals; else (macOS) DNS to an entry
	// that serves its transport on a DNS port must be let through.
	marked bool
}

// linksMarked is killSwitchSettings.marked on this OS.
const linksMarked = runtime.GOOS == "linux"

// killSwitchView is the connection as the kill switch sees it.
type killSwitchView struct {
	// meantUp: the connection is meant up (connecting, connected,
	// retrying, removed): a crash now must fail closed.
	meantUp bool
	// connected is the route table's exemptions while the data plane is
	// up (the connected shape), nil while it is down; tun is its TUN.
	connected *routetable.Exempt
	tun       string
	// entries are the endpoints of the device's links in its section.
	entries []netip.AddrPort
	// due: put it as meant now, past the re-apply gate (killSwitchKeeper
	// keep): the node stops, or a toggle asks.
	due bool
}

// active is whether the rules are meant to be in place.
func (s killSwitchSettings) active(meantUp bool) bool {
	return s.routeScope != routetable.RouteScopeOverlay && (s.on || s.failClosed && meantUp && slices.Contains(crashPresets, s.preset))
}

// refused is whether the toggle is on where the route scope refuses a
// kill switch (KillSwitchOverlayRoutes).
func (s killSwitchSettings) refused() bool {
	return s.on && s.routeScope == routetable.RouteScopeOverlay
}

// rules are the kill switch's rules for v: the down shape (the entries)
// or, connected, the connected one (the TUN, the direct destinations and
// the direct upstreams too), with the LAN when allowed. Down, DNS to the
// LAN is refused even with allow-LAN (owner, 2026-11-12): the OS is back
// on its own resolvers, a home router that forwards lookups in the
// clear. An entry on the LAN that is also its resolver gets none either:
// on Linux the links' sockets pass by their mark, before the refusals;
// on macOS (no mark) only an entry whose transport is on port 53 or 853
// is spared, or its link couldn't come up.
func (s killSwitchSettings) rules(v killSwitchView) firewall.KillSwitchRules {
	var eb, db, lb, ab lists.Builder
	for _, e := range v.entries {
		a := e.Addr()
		_ = eb.AddPrefix(netip.PrefixFrom(a, a.BitLen())) // unmapped, valid
		if !s.marked && (e.Port() == 53 || e.Port() == 853) {
			_ = db.AddPrefix(netip.PrefixFrom(a, a.BitLen()))
		}
	}
	for _, p := range firewall.LAN {
		_ = lb.AddPrefix(p)
	}
	ents, _ := eb.Build()
	r := firewall.KillSwitchRules{Mark: routetable.Mark, Allow: ents}
	if s.allowLAN {
		lan, _ := lb.Build()
		ab.AddSet(ents)
		ab.AddSet(lan)
		r.Allow, _ = ab.Build()
		if v.connected == nil {
			onDNSPorts, _ := db.Build()
			r.NoDNS = lan.Minus(onDNSPorts)
		}
	}
	if v.connected != nil {
		r.TUN, r.Direct, r.Upstreams = v.tun, v.connected.Direct, slices.Clone(v.connected.Upstreams)
	}
	return r
}

// entries are the endpoints of the links in section, their addresses
// unmapped and without a zone.
func entries(section netmap.Section) []netip.AddrPort {
	var out []netip.AddrPort
	for _, l := range section.Links {
		for _, e := range l.Endpoints {
			a := e.Address.Addr().Unmap().WithZone("")
			if ap := netip.AddrPortFrom(a, e.Address.Port()); a.IsValid() && !slices.Contains(out, ap) {
				out = append(out, ap)
			}
		}
	}
	return out
}

// killSwitchKeeper puts the kill switch in place or removes it as asked,
// on the goroutine that runs the node; what it leaves is left when the
// process ends.
type killSwitchKeeper struct {
	newKS func() KillSwitch
	log   *slog.Logger
	// every is the re-apply period (DeviceHost.reapplyEvery); zero is
	// killSwitchReapply. A kill switch it makes gets directTimeout(every).
	every time.Duration
	// ks is the kill switch it holds; nil before the first call, after a
	// Close, and on a host without one.
	ks KillSwitch
	// applied is what was applied without error (nil: nothing, or
	// re-applied at the next call); removed says Close succeeded since.
	applied *firewall.KillSwitchRules
	removed bool
	// held is what the last Apply put in place, without error or with
	// firewall.ErrKillSwitchSkipped (a pf skip, which lasts as long as
	// someone else's setting does): applied again only at reapplyAt.
	// Nil: nothing, or applied again at the next call.
	held *firewall.KillSwitchRules
	// inPlace: rules are in place, as far as it knows: an Apply put them
	// there, with an error or not (firewall.ErrKillSwitchInPlace), and no
	// Close succeeded since. Any other failure leaves what was there.
	inPlace bool
	// failed is the last call's failure; reapplyAt when the rules in
	// place are applied again.
	failed    error
	reapplyAt time.Time
	// now is the clock; nil is time.Now.
	now func() time.Time
}

// keep puts r in place (want), or removes what any run left (!want).
// Applying what is in place again waits for the first call at least
// half a period (every) after the last Apply, after a success or a pf
// skip (firewall.ErrKillSwitchSkipped); after any other failure it is
// the next call's. due skips the wait: the stop's call and a toggle's
// apply for real. A removal that succeeded isn't repeated, due or not;
// one that failed is retried at every call.
func (k *killSwitchKeeper) keep(ctx context.Context, want bool, r firewall.KillSwitchRules, due bool) {
	if k.newKS == nil {
		return
	}
	now := time.Now()
	if k.now != nil {
		now = k.now()
	}
	if !want {
		// Due or not: a stop or toggle while off mustn't run a fresh
		// Close (macOS: pfctl under context.Background) every time.
		if k.removed && k.failed == nil {
			return
		}
		ks := k.ks
		if ks == nil {
			ks = k.newKS()
		}
		k.ks, k.applied, k.held = nil, nil, nil
		if ks == nil {
			k.removed, k.failed, k.inPlace = true, nil, false
			return
		}
		if err := ks.Close(); err != nil {
			k.fail(errors.Join(errKillSwitchRemove, err))
			k.ks = ks // tried again on the next call
			return
		}
		k.removed, k.failed, k.inPlace = true, nil, false
		k.log.Info("kill switch removed")
		return
	}
	if k.held != nil && k.held.Equal(r) && now.Before(k.reapplyAt) && !due {
		return
	}
	every := k.every
	if every == 0 {
		every = killSwitchReapply
	}
	if k.ks == nil {
		if k.ks = k.newKS(); k.ks == nil {
			k.fail(firewall.ErrKillSwitchUnsupported)
			return
		}
	}
	// Every time: a kill switch kept after a failed removal was made
	// there, without it (the same timeout again changes nothing).
	if d, ok := k.ks.(directTimeoutSetter); ok {
		d.SetDirectTimeout(directTimeout(every))
	}
	first := k.applied == nil || !k.applied.Equal(r)
	// Half a period: the ticker's next tick comes a period after the one
	// handled here, which is earlier than a period after now; due at a
	// whole period, every other tick would be skipped (20 s, not 10 s).
	k.reapplyAt = now.Add(every / 2)
	if err := k.ks.Apply(ctx, r); err != nil {
		k.applied, k.held = nil, nil
		if errors.Is(err, firewall.ErrKillSwitchInPlace) {
			k.inPlace, k.removed = true, false
		}
		if errors.Is(err, firewall.ErrKillSwitchSkipped) {
			k.held = &r
		}
		k.fail(err)
		return
	}
	k.applied, k.held, k.removed, k.inPlace, k.failed = &r, &r, false, true, nil
	if first {
		k.log.Info("kill switch in place", "tunnel", onOff(r.TUN != ""), "allowed_ranges", len(r.Allow.Ranges()))
	}
}

// errKillSwitchRemove: removing the kill switch failed.
var errKillSwitchRemove = errors.New("removing the kill switch failed")

func (k *killSwitchKeeper) fail(err error) {
	if k.failed == nil || k.failed.Error() != err.Error() {
		k.log.Warn("kill switch not enforced, retrying", "err", err)
	}
	k.failed = err
}

// status is what Status says of it.
func (k *killSwitchKeeper) status(s killSwitchSettings, active bool) KillSwitchStatus {
	st := KillSwitchStatus{On: s.on, AllowLAN: s.allowLAN, Active: active, Enforced: k.failed == nil}
	switch {
	case k.failed == nil && s.refused():
		st.Enforced, st.Error = false, KillSwitchOverlayRoutes
	case k.failed == nil:
	case errors.Is(k.failed, firewall.ErrKillSwitchUnsupported):
		st.Error = KillSwitchUnsupported
	case errors.Is(k.failed, errKillSwitchRemove):
		st.Error = KillSwitchRemoveFailed
	default:
		st.Error = KillSwitchApplyFailed
	}
	return st
}

// notApplied is the status of a kill switch the node hasn't put as meant
// (KillSwitchNotApplied).
func (s killSwitchSettings) notApplied() KillSwitchStatus {
	if s.refused() {
		return KillSwitchStatus{On: s.on, AllowLAN: s.allowLAN, Error: KillSwitchOverlayRoutes}
	}
	return KillSwitchStatus{On: s.on, AllowLAN: s.allowLAN, Error: KillSwitchNotApplied}
}

// killSwitchSettings are the device's kill switch settings in effect:
// its device file's toggles, else the node's defaults.
func (n *Node) killSwitchSettings() killSwitchSettings {
	n.settingsMu.Lock()
	defer n.settingsMu.Unlock()
	s := killSwitchSettings{on: n.cfg.KillSwitch, allowLAN: n.cfg.AllowLAN, failClosed: n.cfg.FailClosedAfterCrash, preset: n.device.Rules.Preset, marked: linksMarked,
		routeScope: n.cfg.RouteScope}
	if v := n.device.KillSwitch; v != nil {
		s.on = *v
	}
	if v := n.device.AllowLAN; v != nil {
		s.allowLAN = *v
	}
	return s
}

// enforceKillSwitch puts the kill switch in place for v, or removes it,
// as the settings say, and reports it. Only the goroutine that runs a
// device calls it.
func (n *Node) enforceKillSwitch(ctx context.Context, v killSwitchView) {
	s := n.killSwitchSettings()
	active := s.active(v.meantUp)
	n.ks.keep(ctx, active, s.rules(v), v.due)
	st := n.ks.status(s, active)
	n.report.set(func(p *report) { p.killSwitch = st })
}

// ErrKillSwitchNotEnforced is a toggle stored and acted on while the kill
// switch isn't as meant: KillSwitchNotEnforcedError says why.
var ErrKillSwitchNotEnforced = errors.New("agent: the kill switch is not enforced")

// KillSwitchNotEnforcedError is SetKillSwitch or SetAllowLAN that stored
// the toggle, had the node act on it, and left the kill switch not as
// meant (Reason, as Status says it): the toggle stays, and the node
// retries. errors.Is finds ErrKillSwitchNotEnforced in it.
type KillSwitchNotEnforcedError struct{ Reason KillSwitchError }

func (e *KillSwitchNotEnforcedError) Error() string {
	return ErrKillSwitchNotEnforced.Error() + ": " + string(e.Reason)
}

func (e *KillSwitchNotEnforcedError) Is(target error) bool { return target == ErrKillSwitchNotEnforced }

// ErrKillSwitchOverlayRoutes is turning the kill switch on while the
// node routes the overlay alone (Config.RouteScope "overlay"): refused, and
// nothing stored. It would refuse everything outside the overlay, which
// such a device leaves to the OS (another VPN).
var ErrKillSwitchOverlayRoutes = errors.New("agent: the kill switch can't be on while the node routes the overlay alone")

// SetKillSwitch sets a device's kill switch toggle, stored in DeviceFile
// (only the service writes it), and returns once the node acted on it
// (Status shows what it did): nil only when the kill switch is then as
// meant, a *KillSwitchNotEnforcedError when it isn't. ErrServerMode on a
// server; ErrKillSwitchOverlayRoutes to turn it on with overlay-only
// routes (turning it off is taken); ErrNotRunning on a node that stopped,
// which takes the stored toggle at its next start.
func (n *Node) SetKillSwitch(ctx context.Context, on bool) error {
	if on && n.cfg.RouteScope == routetable.RouteScopeOverlay {
		return ErrKillSwitchOverlayRoutes
	}
	return n.setToggle(ctx, func(s *DeviceSettings) { s.KillSwitch = &on }, "kill switch set", "kill_switch", on)
}

// SetAllowLAN sets whether a device's kill switch lets the LAN out
// (firewall.LAN), stored in DeviceFile, and returns once the node acted
// on it, as SetKillSwitch does.
func (n *Node) SetAllowLAN(ctx context.Context, on bool) error {
	return n.setToggle(ctx, func(s *DeviceSettings) { s.AllowLAN = &on }, "allow-LAN set", "allow_lan", on)
}

// setToggle stores the toggle set changes, then has the node's goroutine
// act on it and waits for that, and says whether the kill switch is then
// as meant; a node that stopped takes it at its next start.
func (n *Node) setToggle(ctx context.Context, set func(*DeviceSettings), msg, key string, on bool) error {
	if n.Mode() == ModeServer {
		return ErrServerMode
	}
	n.settingsMu.Lock()
	next := n.device
	set(&next)
	err := n.storeDevice(next)
	n.settingsMu.Unlock()
	if err != nil {
		return err
	}
	s := n.killSwitchSettings()
	n.report.set(func(p *report) { p.killSwitch.On, p.killSwitch.AllowLAN = s.on, s.allowLAN })
	n.logs.Info(msg, key, onOff(on))
	done := make(chan struct{})
	select {
	case n.killSwitchRequests <- done:
	case <-n.stopped:
		return ErrNotRunning
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	// The node published what it did before closing done.
	if st := n.Status().KillSwitch; st.Error != "" {
		return &KillSwitchNotEnforcedError{Reason: st.Error}
	}
	return nil
}
