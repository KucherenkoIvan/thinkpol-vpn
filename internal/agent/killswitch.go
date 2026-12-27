package agent

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"runtime"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

// KillSwitch is the host's kill switch (an nftables table on Linux, a pf anchor
// on macOS, filters on Windows). Apply replaces, and Close removes, what any run left: the rules
// outlive the process.
type KillSwitch interface {
	Apply(ctx context.Context, r firewall.KillSwitchRules) error
	Close() error
}

type KillSwitchStatus struct {
	// On and AllowLocalNetwork are the member's choices, else config.json's
	// defaults.
	On, AllowLocalNetwork bool
	// LocalNetwork are the subnets allow_local_network sends direct and lets out now.
	LocalNetwork []netip.Prefix
	// Active: the rules are meant to be in place now (On, or the crash
	// posture while the connection is meant up).
	Active bool
	// Enforced: the host holds what is meant (in place, or rightly not).
	Enforced bool
	Error    KillSwitchError
}

type KillSwitchError string

const (
	// Putting it in place failed, or it is in place but not whole
	// (firewall.ErrKillSwitchInPlace: on macOS pf skips an interface, or its
	// main ruleset was flushed, which the log says); retried.
	KillSwitchApplyFailed KillSwitchError = "apply_failed"
	// Retried.
	KillSwitchRemoveFailed KillSwitchError = "remove_failed"
	KillSwitchUnsupported  KillSwitchError = "unsupported"
	// The node hasn't put it as meant yet: it hasn't started, or waits as a
	// server's section in device mode, leaving the host as it is.
	KillSwitchNotApplied KillSwitchError = "not_applied"
)

// killSwitchReapply is how often the kill switch in place is applied again, which
// puts back what someone removed of its own table or anchor (`nft flush
// ruleset`; on macOS also Apple's hook, under which the anchor is evaluated, after
// `pfctl -F all` or a pf.conf loaded without it), and on Linux renews the direct
// destinations.
const killSwitchReapply = 10 * time.Second

// directTimeout keeps the direct destinations for as many re-apply periods as
// the defaults do (three).
func directTimeout(every time.Duration) time.Duration {
	return every * (firewall.DirectTimeout / killSwitchReapply)
}

type directTimeoutSetter interface {
	SetDirectTimeout(time.Duration)
}

// killSwitchStopTimeout bounds the last apply as the node returns: a hung pfctl
// mustn't hold the stop.
const killSwitchStopTimeout = 10 * time.Second

// KillSwitchStopNote is logged at a stop and shown in the kill-switch command's
// help (docs/design/security.md, "A stop is not a disconnect").
const KillSwitchStopNote = "a stop leaves the kill switch in place, as a crash does: only the entry nodes (and the local network, where it is allowed) are reachable until the agent runs again; to stop with traffic going direct, `thinkpol quit`; once it is stopped or dead, " + howToRollBack + " removes it"

// warnLeftInPlace also counts a kill switch applied with an error.
func (k *killSwitchKeeper) warnLeftInPlace() {
	if k.inPlace {
		k.log.Warn("the agent stops; " + KillSwitchStopNote)
	}
}

type killSwitchSettings struct {
	on, allowLocalNetwork, failClosed bool
	splitTunnel                       rules.SplitTunnel
	routeScope                        routetable.RouteScope
	// marked: the links' sockets pass the kill switch by their mark (Linux),
	// before its DNS refusals; without it (macOS) DNS to an entry node that serves
	// its transport on a DNS port must be let through.
	marked bool
}

const linksMarked = runtime.GOOS == "linux"

type killSwitchView struct {
	// meantUp: the connection is meant up (connecting, connected,
	// retrying, removed): a crash now must fail closed.
	meantUp bool
	// connected is the route table's exemptions while the data plane is
	// up, nil while it is down; tun is its TUN.
	connected *routetable.Exempt
	tun       string
	endpoints []dataplane.DialedEndpoint
	// learned are for connected only.
	learned []firewall.LearnedWay
	// localNetwork is Node.localNetwork, empty without the local network allowed.
	localNetwork []netip.Prefix
	// due: put it as meant now, not waiting for the re-apply period.
	due bool
	// changing: the data plane is about to go down and come back with another
	// route scope. Whatever the settings, nothing leaves until it did.
	changing bool
}

// active: with the toggle off, a device whose split tunnel isn't the space's still
// fails closed after a crash (PRD D4, "Crash posture").
func (s killSwitchSettings) active(meantUp bool) bool {
	return s.routeScope != routetable.RouteScopeLAN && (s.on || s.failClosed && meantUp && s.splitTunnel != rules.SplitTunnelSpace)
}

// rules are the kill switch's rules for v. Down, DNS to the local network is refused even
// with the local network allowed: the OS is back on its own resolvers, a home router that
// forwards lookups in the clear. An entry node on the local network that is also its resolver
// gets none either: on Linux the links' sockets pass by their mark, before the
// refusals; on macOS (no mark) only an entry node whose transport is on port 53 or 853
// is spared, or its link couldn't come up.
func (s killSwitchSettings) rules(v killSwitchView) firewall.KillSwitchRules {
	var eb, db, ab lists.Builder
	for _, e := range v.endpoints {
		a, port := e.Address.Addr(), e.Address.Port()
		_ = eb.AddPrefix(netip.PrefixFrom(a, a.BitLen()))
		if !s.marked && (port == 53 || port == 853) {
			_ = db.AddPrefix(netip.PrefixFrom(a, a.BitLen()))
		}
	}
	ents, _ := eb.Build()
	r := firewall.KillSwitchRules{Mark: routetable.Mark, Allow: ents}
	if s.allowLocalNetwork {
		var lb lists.Builder
		for _, p := range slices.Concat(v.localNetwork, firewall.LocalNetworkScoped) {
			_ = lb.AddPrefix(p)
		}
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
		r.TUN, r.Direct, r.Upstreams, r.Learned = v.tun, v.connected.Direct, slices.Clone(v.connected.Upstreams), v.learned
	}
	return r
}

// killSwitchKeeper is used only on the goroutine that runs the node; what it
// leaves in place stays when the process ends.
type killSwitchKeeper struct {
	newKS func() KillSwitch
	log   *slog.Logger
	// every is the re-apply period; zero is killSwitchReapply.
	every time.Duration
	// ks is nil before the first call, after a Close, and on a host without
	// one.
	ks KillSwitch
	// applied is what was applied without error (nil: nothing, or
	// re-applied at the next call); removed says Close succeeded since.
	applied *firewall.KillSwitchRules
	removed bool
	// held is what the last Apply put in place, without error or with
	// firewall.ErrKillSwitchOverridden (other software's doing): applied again
	// only at reapplyAt. Nil is applied at the next call.
	held *firewall.KillSwitchRules
	// inPlace: an Apply put rules in place, with an error or not
	// (firewall.ErrKillSwitchInPlace), and no Close succeeded since. Any
	// other failure leaves what was there.
	inPlace   bool
	failed    error
	reapplyAt time.Time
	// now nil is time.Now.
	now func() time.Time
}

// keep puts r in place (want), or removes what any run left (!want). Rules in
// place, if overridden by other software too, are applied again only after half
// a period; any other failure is retried at the next call. due skips the wait. A removal that
// succeeded isn't repeated, due or not.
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
	// there, without it.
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
		if errors.Is(err, firewall.ErrKillSwitchOverridden) {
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

var errKillSwitchRemove = errors.New("removing the kill switch failed")

func (k *killSwitchKeeper) fail(err error) {
	if k.failed == nil || k.failed.Error() != err.Error() {
		k.log.Warn("kill switch not enforced, retrying", "err", err)
	}
	k.failed = err
}

func (k *killSwitchKeeper) status(s killSwitchSettings, active bool) KillSwitchStatus {
	st := KillSwitchStatus{On: s.on, AllowLocalNetwork: s.allowLocalNetwork, Active: active, Enforced: k.failed == nil}
	switch {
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

func (s killSwitchSettings) notApplied() KillSwitchStatus {
	return KillSwitchStatus{On: s.on, AllowLocalNetwork: s.allowLocalNetwork, Error: KillSwitchNotApplied}
}

func (n *Node) killSwitchSettings() killSwitchSettings {
	d := n.settings()
	return killSwitchSettings{on: d.KillSwitch, allowLocalNetwork: d.AllowLocalNetwork, failClosed: n.cfg.FailClosedAfterCrash, splitTunnel: d.Rules.SplitTunnel,
		marked: linksMarked, routeScope: d.RouteScope}
}

// enforceKillSwitch is called only by the goroutine that runs a device.
func (n *Node) enforceKillSwitch(ctx context.Context, v killSwitchView) {
	s := n.killSwitchSettings()
	active := v.changing || s.active(v.meantUp)
	n.ks.keep(ctx, active, s.rules(v), v.due)
	st := n.ks.status(s, active)
	st.LocalNetwork = v.localNetwork
	n.report.set(func(p *report) { p.killSwitch = st })
}

var ErrKillSwitchNotEnforced = errors.New("agent: the kill switch is not enforced")

// KillSwitchNotEnforcedError: the toggle is stored and acted on, but the kill
// switch isn't as meant. The toggle stays, and the node retries. errors.Is finds
// ErrKillSwitchNotEnforced in it.
type KillSwitchNotEnforcedError struct{ Reason KillSwitchError }

func (e *KillSwitchNotEnforcedError) Error() string {
	return ErrKillSwitchNotEnforced.Error() + ": " + string(e.Reason)
}

func (e *KillSwitchNotEnforcedError) Is(target error) bool { return target == ErrKillSwitchNotEnforced }

// SetKillSwitch stores a device's toggle and returns once the node acted on it:
// nil only when the kill switch is then as meant: with overlay-only routes, not
// applied. ErrNotRunning is a stopped node, which takes the stored toggle at its
// next start.
func (n *Node) SetKillSwitch(ctx context.Context, on bool) error {
	return n.setToggle(ctx, func(p *preferencesv1.Preferences) { p.KillSwitch = &on }, "kill switch set", "kill_switch", on)
}

// SetAllowLocalNetwork sets whether the local network the device is on goes direct, past the kill
// switch too, as SetKillSwitch does.
func (n *Node) SetAllowLocalNetwork(ctx context.Context, on bool) error {
	return n.setToggle(ctx, func(p *preferencesv1.Preferences) { p.AllowLocalNetwork = &on }, "local network set", "allow_local_network", on)
}

func (n *Node) setToggle(ctx context.Context, set func(*preferencesv1.Preferences), msg, key string, on bool) error {
	if n.Mode() == ModeServer {
		return ErrServerMode
	}
	n.settingsMu.Lock()
	err := n.setPreference(set)
	n.settingsMu.Unlock()
	if err != nil {
		return err
	}
	s := n.killSwitchSettings()
	n.report.set(func(p *report) { p.killSwitch.On, p.killSwitch.AllowLocalNetwork = s.on, s.allowLocalNetwork })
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
