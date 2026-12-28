package localapi

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// A user removed from the group whose session never carried it loses control
// within membershipCacheTTL. Failures are kept so that during a Directory Services
// outage callers are refused at once: longer than dsTimeout, so that a steady poller
// is refused more often than it waits, and shorter than membershipCacheTTL.
const (
	dsTimeout            = 3 * time.Second
	membershipCacheTTL   = 10 * time.Second
	membershipFailureTTL = 5 * time.Second
	membershipCacheMax   = 64
)

// cachedMembership asks inner one lookup at a time and keeps answers and failures. A
// caller that leaves stops waiting; its lookup runs on and is kept.
type cachedMembership struct {
	inner      Membership
	timeout    time.Duration
	ttl        time.Duration
	failureTTL time.Duration
	now        func() time.Time

	// lookupSlot is the right to ask inner, held until the lookup ends: a
	// caller that waited for it finds the answer the one before it got.
	lookupSlot chan struct{}
	mu         sync.Mutex
	answers    map[membershipKey]membershipAnswer
}

type membershipKey struct{ user, group string }

type membershipAnswer struct {
	member bool
	err    error
	until  time.Time
}

func newCachedMembership(inner Membership) *cachedMembership {
	return &cachedMembership{
		inner:      inner,
		timeout:    dsTimeout,
		ttl:        membershipCacheTTL,
		failureTTL: membershipFailureTTL,
		now:        time.Now,
		lookupSlot: make(chan struct{}, 1),
		answers:    map[membershipKey]membershipAnswer{},
	}
}

func (m *cachedMembership) IsMember(ctx context.Context, user, group string) (bool, error) {
	k := membershipKey{user, group}
	if a, ok := m.cached(k); ok {
		return a.member, a.err
	}
	select {
	case m.lookupSlot <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	if a, ok := m.cached(k); ok {
		<-m.lookupSlot
		return a.member, a.err
	}
	done := make(chan membershipAnswer, 1)
	go func() {
		defer func() { <-m.lookupSlot }()
		done <- m.lookup(k)
	}()
	select {
	case a := <-done:
		return a.member, a.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// lookup doesn't end with its caller: the answer doesn't depend on who asked. inner
// must not panic: lookup runs on its own goroutine, which grpckit's panic recovery
// doesn't cover.
func (m *cachedMembership) lookup(k membershipKey) membershipAnswer {
	ctx, cancel := context.WithTimeout(context.Background(), m.timeout)
	defer cancel()
	member, err := m.inner.IsMember(ctx, k.user, k.group)
	if ctx.Err() != nil {
		// Past the deadline, even an answer doesn't count.
		member, err = false, fmt.Errorf("no answer within %v: %w", m.timeout, ctx.Err())
	}
	a := membershipAnswer{member: member, until: m.now().Add(m.ttl)}
	if err != nil {
		a = membershipAnswer{err: err, until: m.now().Add(m.failureTTL)}
	}
	m.keep(k, a)
	return a
}

func (m *cachedMembership) cached(k membershipKey) (membershipAnswer, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.answers[k]
	if !ok || !m.now().Before(a.until) {
		return membershipAnswer{}, false
	}
	return a, true
}

func (m *cachedMembership) keep(k membershipKey, a membershipAnswer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.answers) >= membershipCacheMax {
		now := m.now()
		for old, oa := range m.answers {
			if !now.Before(oa.until) {
				delete(m.answers, old)
			}
		}
		if len(m.answers) >= membershipCacheMax {
			clear(m.answers)
		}
	}
	m.answers[k] = a
}
