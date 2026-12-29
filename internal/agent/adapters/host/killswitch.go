package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// Firewall is the OS's kill switch (an nftables table on Linux, a pf anchor on macOS,
// filters on Windows). Apply replaces, and Close removes, what any run left: the rules
// outlive the process.
type Firewall interface {
	Apply(ctx context.Context, r firewall.KillSwitchRules) error
	Close() error
}

// killSwitchReapply is how often the kill switch in place is applied again, which
// puts back what someone removed of its own table or anchor (`nft flush
// ruleset`; on macOS also Apple's hook, under which the anchor is evaluated, after
// `pfctl -F all` or a pf.conf loaded without it), and on Linux renews the direct
// destinations.
const killSwitchReapply = 10 * time.Second

// ReapplyEvery is the longest a kill switch that holds may go without a Hold.
func (d *Device) ReapplyEvery() time.Duration {
	if d.KillSwitchReapply > 0 && d.KillSwitchReapply < killSwitchReapply {
		return d.KillSwitchReapply
	}
	return killSwitchReapply
}

// directTimeout keeps the direct destinations for as many re-apply periods as
// the defaults do (three).
func directTimeout(every time.Duration) time.Duration {
	return every * (firewall.DirectTimeout / killSwitchReapply)
}

type directTimeoutSetter interface {
	SetDirectTimeout(time.Duration)
}

// KillSwitch is ports.KillSwitch, for the goroutine that runs the node; what it leaves in
// place stays when the process ends.
type KillSwitch struct {
	dev *Device
	net *Network // with the tunnel up, has what goes around it
	log *slog.Logger
	// fw is nil before the first call, after a Close, and on a host without one.
	fw Firewall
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
}

func NewKillSwitch(dev *Device, net *Network, log *slog.Logger) *KillSwitch {
	return &KillSwitch{dev: dev, net: net, log: log}
}

// InPlace also counts a kill switch applied with an error.
func (k *KillSwitch) InPlace() bool { return k.inPlace }

func (k *KillSwitch) rules(l domain.MayLeave) firewall.KillSwitchRules {
	r := firewall.KillSwitchRules{Mark: routetable.Mark, Allow: l.Allow, NoDNS: l.NoDNS}
	k.net.mu.Lock()
	defer k.net.mu.Unlock()
	if e, routed := k.net.exempt(); l.Tunnel && routed {
		r.TUN, r.SitesTUN, r.Direct, r.Upstreams, r.Learned = k.net.tun, e.SitesTUN, e.Direct, slices.Clone(e.Upstreams), k.net.learned
	}
	return r
}

// Remove isn't repeated once it succeeded: a stop or a toggle while off mustn't run a
// fresh Close (macOS: pfctl) every time.
func (k *KillSwitch) Remove() error {
	if k.dev.NewKillSwitch == nil || k.removed && k.failed == nil {
		return nil
	}
	fw := k.fw
	if fw == nil {
		fw = k.dev.NewKillSwitch()
	}
	k.fw, k.applied, k.held = nil, nil, nil
	if fw != nil {
		if err := fw.Close(); err != nil {
			k.fw = fw // tried again on the next call
			return k.fail(fmt.Errorf("removing the kill switch failed: %w", err))
		}
		k.log.Info("kill switch removed")
	}
	k.removed, k.failed, k.inPlace = true, nil, false
	return nil
}

// Hold applies rules that are in place, if overridden by other software too, again only
// after half a period, or if due; any other failure is retried at the next call.
func (k *KillSwitch) Hold(ctx context.Context, l domain.MayLeave, due bool) error {
	if k.dev.NewKillSwitch == nil {
		return nil
	}
	now, r := time.Now(), k.rules(l)
	if k.held != nil && k.held.Equal(r) && now.Before(k.reapplyAt) && !due {
		return k.failed
	}
	if k.fw == nil {
		if k.fw = k.dev.NewKillSwitch(); k.fw == nil {
			return k.fail(ports.ErrKillSwitchUnsupported)
		}
	}
	every := k.dev.ReapplyEvery()
	// Every time: a kill switch kept after a failed removal was made
	// there, without it.
	if d, ok := k.fw.(directTimeoutSetter); ok {
		d.SetDirectTimeout(directTimeout(every))
	}
	first := k.applied == nil || !k.applied.Equal(r)
	// Half a period: the ticker's next tick comes a period after the one
	// handled here, which is earlier than a period after now; due at a
	// whole period, every other tick would be skipped (20 s, not 10 s).
	k.reapplyAt = now.Add(every / 2)
	if err := k.fw.Apply(ctx, r); err != nil {
		k.applied, k.held = nil, nil
		if errors.Is(err, firewall.ErrKillSwitchInPlace) {
			k.inPlace, k.removed = true, false
		}
		if errors.Is(err, firewall.ErrKillSwitchOverridden) {
			k.held = &r
		}
		return k.fail(err)
	}
	k.applied, k.held, k.removed, k.inPlace, k.failed = &r, &r, false, true, nil
	if first {
		k.log.Info("kill switch in place", "tunnel", onOff(r.TUN != ""), "allowed_ranges", len(r.Allow.Ranges()))
	}
	return nil
}

func (k *KillSwitch) fail(err error) error {
	if errors.Is(err, firewall.ErrKillSwitchUnsupported) {
		err = fmt.Errorf("%w: %w", ports.ErrKillSwitchUnsupported, err)
	}
	if k.failed == nil || k.failed.Error() != err.Error() {
		k.log.Warn("kill switch not enforced, retrying", "err", err)
	}
	k.failed = err
	return err
}
