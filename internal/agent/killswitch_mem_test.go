package agent

import (
	"context"
	"errors"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
)

// memKillSwitches is a host's kill switch in memory: what any of its
// KillSwitches put in place stays until one of them closes it, as the
// host's table outlives a run.
type memKillSwitches struct {
	mu sync.Mutex
	in *firewall.KillSwitchRules
	// fail: Apply fails with it, putting the rules in place all the same
	// when it wraps firewall.ErrKillSwitchInPlace.
	fail      error
	failClose error // Close fails with it
	// delay holds every Apply and Close back, as a slow pfctl or nft does.
	delay time.Duration
	// applies counts the Applies.
	applies int
	// removals counts the Closes that took rules away.
	removals int
}

func (h *memKillSwitches) new() host.Firewall { return memKillSwitch{h} }

// rules is what is in place; nil: nothing.
func (h *memKillSwitches) rules() *firewall.KillSwitchRules {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.in
}

func (h *memKillSwitches) put(r *firewall.KillSwitchRules) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.in = r
}

// count is how many Applies there were.
func (h *memKillSwitches) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.applies
}

func (h *memKillSwitches) removed() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.removals
}

func (h *memKillSwitches) failWith(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fail = err
}

func (h *memKillSwitches) slowBy(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.delay = d
}

func (h *memKillSwitches) wait() {
	h.mu.Lock()
	d := h.delay
	h.mu.Unlock()
	if d > 0 {
		bubble.Sleep(d)
	}
}

func (h *memKillSwitches) failCloseWith(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.failClose = err
}

type memKillSwitch struct{ h *memKillSwitches }

func (k memKillSwitch) Apply(_ context.Context, r firewall.KillSwitchRules) error {
	k.h.wait()
	k.h.mu.Lock()
	defer k.h.mu.Unlock()
	k.h.applies++
	if k.h.fail == nil || errors.Is(k.h.fail, firewall.ErrKillSwitchInPlace) {
		k.h.in = &r
	}
	return k.h.fail
}

func (k memKillSwitch) Close() error {
	k.h.wait()
	k.h.mu.Lock()
	defer k.h.mu.Unlock()
	if k.h.failClose != nil {
		return k.h.failClose
	}
	if k.h.in != nil {
		k.h.removals++
	}
	k.h.in = nil
	return nil
}
