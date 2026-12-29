package localapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/peer"

	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// fakeMembership answers from a set of members, or fails with err, and
// counts what it was asked.
type fakeMembership struct {
	mu      sync.Mutex
	members map[string]bool
	err     error
	asked   int
}

func (f *fakeMembership) IsMember(_ context.Context, user, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	return f.members[user], f.err
}

// membershipFunc is a Membership that is a function.
type membershipFunc func(ctx context.Context, user, group string) (bool, error)

func (f membershipFunc) IsMember(ctx context.Context, user, group string) (bool, error) {
	return f(ctx, user, group)
}

// xucred's 16 groups, none of them the API's; 987654 appears nowhere else,
// so a log that has it lists the groups.
var sixteenGroups = []string{"20", "12", "61", "79", "80", "81", "98", "987654", "33", "100", "204", "250", "395", "398", "399", "400"}

func TestTheOSIsAskedAboutGroupsTheCallerDidntBring(t *testing.T) {
	ctx := context.Background()
	members := &fakeMembership{members: map[string]bool{"1000": true}}
	p := Policy{Service: "990", Group: "50", Membership: members}
	for _, tc := range []struct {
		name string
		c    Caller
		want Access
	}{
		{"a member past the first 16", Caller{User: "1000", Groups: sixteenGroups}, AccessControl},
		{"a member added since login", Caller{User: "1000", Groups: []string{"20"}}, AccessControl},
		{"not a member", Caller{User: "1001", Groups: sixteenGroups}, AccessNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := p.access(ctx, tc.c); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTheOSIsNotAskedWhenTheCredentialsSettleIt(t *testing.T) {
	ctx := context.Background()
	members := &fakeMembership{members: map[string]bool{"1000": true}}
	p := Policy{Service: "990", Group: "50", Membership: members}
	for _, c := range []Caller{{Admin: true}, {User: "990"}, {User: "1001", Groups: []string{"50"}}} {
		_, _ = p.access(ctx, c)
	}
	if members.asked != 0 {
		t.Errorf("asked %d times about callers the recorded credentials settle", members.asked)
	}
	if got, _ := (Policy{Service: "990", Membership: members}).access(ctx, Caller{User: "1000"}); got != AccessNone || members.asked != 0 {
		t.Errorf("no group: got %v, asked %d times", got, members.asked)
	}
}

func TestAFailedLookupIsNotAMember(t *testing.T) {
	failing := Policy{Service: "990", Group: "50", Membership: &fakeMembership{members: map[string]bool{"1000": true}, err: errors.New("no answer")}}
	if got, err := failing.access(context.Background(), Caller{User: "1000", Groups: sixteenGroups}); got != AccessNone || err == nil {
		t.Errorf("got %v, %v; want none and the error", got, err)
	}
}

// fakeClock is a settable now.
func fakeClock(m *cachedMembership) *time.Time {
	now := time.Unix(1000, 0)
	m.now = func() time.Time { return now }
	return &now
}

func TestMembershipAnswersAreKept(t *testing.T) {
	ctx := context.Background()
	f := &fakeMembership{members: map[string]bool{"1000": true}}
	m := newCachedMembership(f)
	now := fakeClock(m)
	for range 3 {
		if ok, err := m.IsMember(ctx, "1000", "50"); !ok || err != nil {
			t.Fatalf("member: %v, %v", ok, err)
		}
		if ok, err := m.IsMember(ctx, "1001", "50"); ok || err != nil {
			t.Fatalf("not a member: %v, %v", ok, err)
		}
	}
	if f.asked != 2 {
		t.Errorf("asked %d times; want each answer kept", f.asked)
	}
	*now = now.Add(m.ttl)
	f.members["1000"] = false
	if ok, _ := m.IsMember(ctx, "1000", "50"); ok || f.asked != 3 {
		t.Errorf("after the ttl: member %v, asked %d times; want asked again", ok, f.asked)
	}
}

// While Directory Services is down, callers are refused at once, and it
// is asked again soon after.
func TestMembershipFailuresAreKeptBriefly(t *testing.T) {
	ctx := context.Background()
	f := &fakeMembership{members: map[string]bool{"1002": true}, err: errors.New("opendirectoryd is down")}
	m := newCachedMembership(f)
	now := fakeClock(m)
	for range 3 {
		if ok, err := m.IsMember(ctx, "1002", "50"); ok || err == nil || !strings.Contains(err.Error(), "opendirectoryd is down") {
			t.Errorf("a failed lookup: %v, %v; want not a member and the error", ok, err)
		}
	}
	if f.asked != 1 {
		t.Errorf("asked %d times; want the failure kept", f.asked)
	}
	*now = now.Add(m.failureTTL)
	f.err = nil
	if ok, err := m.IsMember(ctx, "1002", "50"); !ok || err != nil || f.asked != 2 {
		t.Errorf("after the failure's ttl: %v, %v, asked %d times; want asked again", ok, err, f.asked)
	}
	// Longer than a lookup may take, so that a steady poller is mostly
	// answered at once; shorter than an answer.
	if m.failureTTL <= m.timeout || m.failureTTL >= m.ttl {
		t.Errorf("a failure kept %v, an answer %v, a lookup's timeout %v", m.failureTTL, m.ttl, m.timeout)
	}
}

func TestAHungMembershipLookupIsCutOff(t *testing.T) {
	hung := newCachedMembership(membershipFunc(func(ctx context.Context, _, _ string) (bool, error) {
		<-ctx.Done()
		return true, nil
	}))
	hung.timeout = 20 * time.Millisecond
	done := make(chan error, 1)
	go func() {
		ok, err := hung.IsMember(context.Background(), "1000", "50")
		if ok {
			err = errors.New("a member")
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a lookup past its timeout: %v; want not a member, timed out", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("a hung lookup wasn't cut off")
	}
}

// A caller that hangs up mid-lookup stops waiting, and the lookup runs on
// for the next caller: what Directory Services says doesn't depend on who
// asked, and an impatient poller would otherwise never fill the cache.
func TestAnAbandonedMembershipLookupIsKept(t *testing.T) {
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	m := newCachedMembership(membershipFunc(func(ctx context.Context, _, _ string) (bool, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return true, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}))
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	if ok, err := m.IsMember(ctx, "1000", "50"); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned: %v, %v", ok, err)
	}
	close(release)
	if ok, err := m.IsMember(context.Background(), "1000", "50"); !ok || err != nil || calls.Load() != 1 {
		t.Errorf("the next caller: %v, %v after %d lookups; want the abandoned one's answer", ok, err, calls.Load())
	}
}

// Many callers at once fork one dsmemberutil: the others wait and take its
// answer.
func TestMembershipLookupsRunOneAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var running, peak, calls atomic.Int32
		m := newCachedMembership(membershipFunc(func(context.Context, string, string) (bool, error) {
			calls.Add(1)
			n := running.Add(1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			<-release
			running.Add(-1)
			return true, nil
		}))
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if ok, err := m.IsMember(context.Background(), "1000", "50"); !ok || err != nil {
					t.Errorf("a waiter: %v, %v", ok, err)
				}
			})
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		if peak.Load() != 1 {
			t.Errorf("%d lookups at once; want 1", peak.Load())
		}
		if calls.Load() != 1 {
			t.Errorf("%d lookups; want 1 (the waiters take its answer)", calls.Load())
		}
	})
}

func TestAMembershipWaiterThatLeavesStopsWaiting(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	m := newCachedMembership(membershipFunc(func(context.Context, string, string) (bool, error) {
		close(started)
		<-release
		return true, nil
	}))
	go func() { _, _ = m.IsMember(context.Background(), "1000", "50") }()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := m.IsMember(ctx, "1001", "50")
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("a waiter that left: %v; want canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("a waiter that left still waits for the lookup slot")
	}
}

func TestMembershipCacheIsBounded(t *testing.T) {
	f := &fakeMembership{}
	m := newCachedMembership(f)
	for uid := range 3 * membershipCacheMax {
		_, _ = m.IsMember(context.Background(), strconv.Itoa(uid), "50")
	}
	if n := len(m.answers); n > membershipCacheMax {
		t.Errorf("%d answers kept", n)
	}
}

// A full cache drops the expired answers first and keeps the fresh ones.
func TestAFullMembershipCacheDropsTheExpired(t *testing.T) {
	ctx := context.Background()
	f := &fakeMembership{}
	m := newCachedMembership(f)
	now := fakeClock(m)
	for uid := range membershipCacheMax - 1 {
		_, _ = m.IsMember(ctx, strconv.Itoa(uid), "50")
	}
	*now = now.Add(m.ttl)
	fresh, fresher := "fresh", "fresher"
	_, _ = m.IsMember(ctx, fresh, "50")   // the cache is full now
	_, _ = m.IsMember(ctx, fresher, "50") // the expired go
	asked := f.asked
	_, _ = m.IsMember(ctx, fresh, "50")
	if f.asked != asked {
		t.Errorf("a fresh answer was dropped with the expired ones")
	}
	if n := len(m.answers); n != 2 {
		t.Errorf("%d answers kept; want the 2 fresh ones", n)
	}
}

// refusalLog is a text log without the time, which could hold any digits.
func refusalLog(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
}

func callerCtx(c Caller) context.Context {
	return peer.NewContext(context.Background(), &peer.Peer{AuthInfo: c})
}

// A refusal names the caller's uid, what the call needed and the group it
// was checked against, never the caller's groups.
func TestARefusalIsLoggedWithTheUIDAndTheGroup(t *testing.T) {
	var buf bytes.Buffer
	p := Policy{Service: "990", Group: "4242", Membership: &fakeMembership{}}
	ctx := callerCtx(Caller{User: "1001", Groups: sixteenGroups})
	if err := p.allow(ctx, refusalLog(&buf), localapiv1.LocalService_GetStatus_FullMethodName); RefusalIn(err).Code != PermissionDenied {
		t.Fatalf("got %v", err)
	}
	out := buf.String()
	for _, want := range []string{"level=INFO", "local API call refused", "refusal=permission_denied", "uid=1001", "group=4242", "needs=control", "has=none", "recorded_groups=16"} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q lacks %q", out, want)
		}
	}
	if strings.Contains(out, "987654") {
		t.Errorf("log %q lists the caller's groups", out)
	}
}

func TestAnAllowedCallIsNotLogged(t *testing.T) {
	var buf bytes.Buffer
	member := Policy{Service: "990", Group: "4242", Membership: &fakeMembership{members: map[string]bool{"1001": true}}}
	if err := member.allow(callerCtx(Caller{User: "1001", Groups: sixteenGroups}), refusalLog(&buf), localapiv1.LocalService_GetStatus_FullMethodName); err != nil || buf.Len() != 0 {
		t.Errorf("a member by the OS: %v, logged %q", err, buf.String())
	}
}

func TestACallWithoutCredentialsIsRefused(t *testing.T) {
	var buf bytes.Buffer
	p := Policy{Service: "990", Group: "4242", Membership: &fakeMembership{members: map[string]bool{"1001": true}}}
	if err := p.allow(context.Background(), refusalLog(&buf), localapiv1.LocalService_GetStatus_FullMethodName); RefusalIn(err).Code != PermissionDenied || !strings.Contains(buf.String(), "no peer credentials") {
		t.Errorf("no credentials: %v, logged %q", err, buf.String())
	}
}

// rootsCall is one that methodAccess doesn't list, so everything is needed for it.
const rootsCall = "/thinkpol.localapi.v1.LocalService/NotListed"

// Each refusal says which case it is: a caller asking for root's call, a
// stranger, or a caller the OS couldn't place.
func TestRefusalsSayWhy(t *testing.T) {
	down := &fakeMembership{err: errors.New("opendirectoryd is down")}
	timedOut := &fakeMembership{err: fmt.Errorf("no answer within 3s: %w", context.DeadlineExceeded)}
	ok := &fakeMembership{members: map[string]bool{"1001": true}}
	status := localapiv1.LocalService_GetStatus_FullMethodName
	for _, tc := range []struct {
		name    string
		members Membership
		gids    []string
		method  string
		want    string
		inLog   []string
	}{
		{"a member asks for root's call", ok, []string{"4242"}, rootsCall, RootOnly, []string{"level=INFO", "refusal=root_only", "needs=admin"}},
		{"a stranger asks for the status", &fakeMembership{}, sixteenGroups, status, PermissionDenied, []string{"level=INFO", "refusal=permission_denied", "has=none"}},
		{"asking the OS fails, for the status", down, sixteenGroups, status, MembershipCheckFailed, []string{"level=WARN", "refusal=membership_check_failed", "opendirectoryd is down"}},
		{"the OS doesn't answer in time", timedOut, sixteenGroups, status, MembershipUnknown, []string{"level=WARN", "refusal=membership_unknown", "no answer within"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			p := Policy{Service: "990", Group: "4242", Membership: tc.members}
			err := p.allow(callerCtx(Caller{User: "1001", Groups: tc.gids}), refusalLog(&buf), tc.method)
			if RefusalIn(err).Code != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			for _, want := range tc.inLog {
				if !strings.Contains(buf.String(), want) {
					t.Errorf("log %q lacks %q", buf.String(), want)
				}
			}
		})
	}
}

// No group grants root's call, so the OS isn't asked about it, and the
// refusal doesn't depend on whether it could answer.
func TestARootCallIsRefusedWithoutAskingTheOS(t *testing.T) {
	for _, members := range []*fakeMembership{{members: map[string]bool{"1001": true}}, {}, {err: errors.New("opendirectoryd is down")}} {
		var buf bytes.Buffer
		p := Policy{Service: "990", Group: "4242", Membership: members}
		err := p.allow(callerCtx(Caller{User: "1001", Groups: sixteenGroups}), refusalLog(&buf), rootsCall)
		if RefusalIn(err).Code != RootOnly || members.asked != 0 {
			t.Errorf("%+v: %v, asked %d times; want root_only, not asked", members, err, members.asked)
		}
		if out := buf.String(); !strings.Contains(out, "refusal=root_only") || strings.Contains(out, "has=") {
			t.Errorf("log %q: want root_only, without what wasn't looked up", out)
		}
	}
}

// A caller that hangs up, or whose own deadline passes, while the OS is
// asked isn't refused, and its leaving isn't logged as the OS failing.
func TestACallerThatLeftIsNotRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		leave func(parent context.Context, asked <-chan struct{}) (context.Context, context.CancelFunc)
		want  error
	}{
		{"it hangs up", func(parent context.Context, asked <-chan struct{}) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(parent)
			go func() {
				<-asked
				cancel()
			}()
			return ctx, cancel
		}, context.Canceled},
		// A deadline isn't a cancel: judging by context.Canceled would
		// report this one as the OS failing.
		{"its deadline passes", func(parent context.Context, _ <-chan struct{}) (context.Context, context.CancelFunc) {
			return context.WithTimeout(parent, 20*time.Millisecond)
		}, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			asked, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			hung := newCachedMembership(membershipFunc(func(ctx context.Context, _, _ string) (bool, error) {
				close(asked)
				select {
				case <-release:
				case <-ctx.Done():
				}
				return false, errors.New("opendirectoryd is down")
			}))
			p := Policy{Service: "990", Group: "4242", Membership: hung}
			ctx, cancel := tc.leave(callerCtx(Caller{User: "1001", Groups: sixteenGroups}), asked)
			defer cancel()
			err := p.allow(ctx, refusalLog(&buf), localapiv1.LocalService_GetStatus_FullMethodName)
			if !errors.Is(err, tc.want) || RefusalIn(err).Code != "" {
				t.Errorf("got %v; want %v, no refusal", err, tc.want)
			}
			if strings.Contains(buf.String(), "level=WARN") || strings.Contains(buf.String(), "refused") {
				t.Errorf("logged %q", buf.String())
			}
		})
	}
}
