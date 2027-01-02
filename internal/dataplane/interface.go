package dataplane

import (
	"context"
	"log/slog"
	"net/netip"
	"slices"
	"time"
)

// InterfaceConfigurator is safe for concurrent use. Apply is all or nothing,
// and changes nothing when c is already in place. Close removes the addresses
// Apply added and restores what it changed.
type InterfaceConfigurator interface {
	Apply(ctx context.Context, c InterfaceConfig) error
	Close() error
}

// Repeater sends a program's broadcast to this machine's local network as well, used while that
// is outside the tunnel: the rules have it go direct, or with EngineConfig.LAN.
type Repeater interface {
	// Repeat never waits, and keeps nothing of packet. The network has to be one of networks.
	Repeat(packet []byte, networks []netip.Prefix)
	Close() error
}

type InterfaceConfig struct {
	Name string
	// Addrs have their on-link prefix length.
	Addrs []netip.Prefix
	// Broadcasts: this machine's programs have hearers, and ask the interface for the address
	// that reaches them all.
	Broadcasts bool
	// Zero leaves the interface's MTU alone.
	MTU int
	// False leaves the link's state alone.
	Up bool
}

const (
	// reapplyDebounce gathers the link events of one bounce into one re-apply.
	reapplyDebounce = 200 * time.Millisecond
	// reapplyCooldown is the least time between two re-applies.
	reapplyCooldown = time.Second
	reapplyRetry    = 5 * time.Second
)

// watchInterface is needed because Linux drops a TUN's IPv6 addresses when its
// link goes down (and something may have changed its MTU meanwhile), and the
// next map may be far off. A link that is down is left down.
func (e *Engine) watchInterface() {
	defer close(e.interfaceWatched)
	var retry <-chan time.Time
	var coolUntil time.Time
	failing := false
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-e.router.LinkUp():
			if !e.settleLinkEvents(coolUntil) {
				return
			}
		case <-retry:
		}
		retry = nil
		if e.router.LinkDown() {
			continue // its coming up is the next event
		}
		applied, ifc, err := e.reapplyInterface()
		if !applied {
			continue
		}
		coolUntil = time.Now().Add(reapplyCooldown)
		if err != nil {
			if !failing {
				e.logger().Warn("overlay interface: re-applying it after a link event failed, retrying while the link is up",
					"in", reapplyRetry, "err", err)
			} else {
				e.debug("overlay interface: re-applying it failed again", "err", err)
			}
			failing = true
			retry = time.After(reapplyRetry)
			continue
		}
		failing = false
		ipv6 := slices.ContainsFunc(ifc.Addrs, func(p netip.Prefix) bool { return p.Addr().Is6() })
		e.logger().Info("overlay interface re-applied", "reason", "link event", "mtu", ifc.MTU, "ipv6", ipv6)
	}
}

// settleLinkEvents returns false if the engine closed meanwhile.
func (e *Engine) settleLinkEvents(coolUntil time.Time) bool {
	wait := reapplyDebounce
	if d := time.Until(coolUntil); d > wait {
		wait = d
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return false
		case <-e.router.LinkUp():
		case <-timer.C:
			return true
		}
	}
}

// applied is false when no Apply has configured the interface yet, or the
// engine is closing.
func (e *Engine) reapplyInterface() (applied bool, ifc InterfaceConfig, err error) {
	e.serial.Lock()
	defer e.serial.Unlock()
	e.mu.Lock()
	cur, closed := e.ifc, e.closed
	e.mu.Unlock()
	if closed || cur == nil || e.ctx.Err() != nil {
		return false, InterfaceConfig{}, nil
	}
	ifc = *cur
	ifc.Up = false // up when the event came; if it went down since, it stays down
	err = e.cfg.Interface.Apply(e.ctx, ifc)
	if e.ctx.Err() != nil {
		return false, InterfaceConfig{}, nil
	}
	if err == nil {
		e.mu.Lock()
		e.ifcReapplies++
		e.mu.Unlock()
	}
	return true, ifc, err
}

func (e *Engine) logger() *slog.Logger {
	if e.cfg.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return e.cfg.Log
}
