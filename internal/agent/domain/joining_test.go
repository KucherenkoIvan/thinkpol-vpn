package domain_test

import (
	"crypto/ed25519"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var linkUntil = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

// joinLink is a link to the server at 192.0.2.host.
func joinLink(t *testing.T, host byte) string {
	t.Helper()
	signing, _, _ := ed25519.GenerateKey(nil)
	text, err := join.Link{
		Server: netmap.Endpoint{Transport: linksettings.UDP, Address: netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 0, 2, host}), 443), Credential: []byte("the secret of the place, in a link")},
		Space:  netmap.NewSpaceID(), SigningKey: signing, Admin: netmap.GenerateNodeKey().Public(), Until: linkUntil,
	}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func freshKeys() domain.JoinKeys {
	return domain.JoinKeys{Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
}

// How long a join request is kept for, and when joining is over, by the clock and what the
// server says: before and after the link's end, over a restart too.
func TestHowLongAMachineGoesOnJoining(t *testing.T) {
	const hour = time.Hour
	type joining = domain.Joining
	// at is from the link's end.
	ask := func(at time.Duration) func(*joining) { return func(j *joining) { j.Ask(linkUntil.Add(at)) } }
	dialed := func(refused bool, at time.Duration, times int) func(*joining) {
		return func(j *joining) {
			for range times {
				j.Dialed(refused, refused, linkUntil.Add(at))
			}
		}
	}
	answered := func(o join.Outcome) func(*joining) { return func(j *joining) { j.Answered(o) } }
	kept := func(j *joining) { j.Answered(join.Kept); j.Wait("a code") }
	for name, tc := range map[string]struct {
		kept     bool // by an earlier run
		steps    []func(*joining)
		state    domain.JoinState
		keeps    bool // what a restart goes by
		deadline time.Duration
	}{
		"asks":                               {false, []func(*joining){ask(-hour)}, domain.JoinConnecting, false, 0},
		"asks after the link's end":          {false, []func(*joining){ask(0)}, domain.JoinEnded, false, 0},
		"is waiting":                         {false, []func(*joining){ask(-hour), kept}, domain.JoinWaiting, true, 10 * time.Minute},
		"waited past the end":                {false, []func(*joining){ask(-hour), kept, (*joining).Passed}, domain.JoinEnded, false, 10 * time.Minute},
		"was off for six days past the end":  {true, []func(*joining){ask(6 * 24 * hour)}, domain.JoinConnecting, true, 7 * 24 * hour},
		"was off for a week past the end":    {true, []func(*joining){ask(7 * 24 * hour)}, domain.JoinEnded, true, 7 * 24 * hour},
		"is refused twice":                   {false, []func(*joining){ask(-hour), dialed(true, -hour, 2)}, domain.JoinConnecting, false, 0},
		"is refused three times":             {false, []func(*joining){ask(-hour), dialed(true, -hour, 3)}, domain.JoinEnded, false, 0},
		"is refused, but not in a row":       {false, []func(*joining){ask(-hour), dialed(true, -hour, 2), dialed(false, -hour, 1), dialed(true, -hour, 2)}, domain.JoinConnecting, false, 0},
		"is refused twice, connected anew":   {false, []func(*joining){ask(-hour), dialed(true, -hour, 2), ask(-hour), dialed(true, -hour, 2)}, domain.JoinConnecting, false, 0},
		"waits for a server that starts":     {true, []func(*joining){ask(-hour), dialed(true, -hour, 100)}, domain.JoinConnecting, true, 7 * 24 * hour},
		"waits for one no longer, after end": {true, []func(*joining){ask(hour), dialed(true, hour, 3)}, domain.JoinEnded, true, 7 * 24 * hour},
		"is approved":                        {false, []func(*joining){ask(-hour), kept, answered(join.Approved)}, domain.JoinApproved, true, 10 * time.Minute},
		"is declined":                        {false, []func(*joining){ask(-hour), kept, answered(join.Declined)}, domain.JoinDeclined, false, 10 * time.Minute},
		"finds the link used":                {false, []func(*joining){ask(-hour), answered(join.Used)}, domain.JoinUsed, false, 0},
		"finds it over":                      {true, []func(*joining){ask(hour), answered(join.Ended)}, domain.JoinEnded, false, 7 * 24 * hour},
		"has joined":                         {false, []func(*joining){ask(-hour), answered(join.Approved), (*joining).Joined}, domain.JoinJoined, true, 0},
	} {
		j, err := domain.ResumeJoining(domain.JoinRecord{JoinRequest: domain.JoinRequest{Link: joinLink(t, 1)}, Kept: tc.kept})
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range tc.steps {
			step(j)
		}
		if j.Progress().State != tc.state || j.Record().Kept != tc.keeps || !j.Deadline().Equal(linkUntil.Add(tc.deadline)) {
			t.Errorf("%s: %v, kept %v, until %v after the link's end; want %v, %v, %v", name, j.Progress().State, j.Record().Kept, j.Deadline().Sub(linkUntil), tc.state, tc.keeps, tc.deadline)
		}
	}
}

// What the last try failed with is said until one works, and not once it is over.
func TestWhatJoiningFailsWith(t *testing.T) {
	now := linkUntil.Add(-time.Hour)
	j, err := domain.ResumeJoining(domain.JoinRecord{JoinRequest: domain.JoinRequest{Link: joinLink(t, 1)}})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		what string
		do   func()
		want domain.JoinFailure
		at   bool // it failed just now
	}{
		{"the first dial", func() { j.Dialed(false, false, now) }, 0, false},
		{"no answer, dialed again", func() { j.Dialed(false, false, now) }, domain.JoinUnreachable, true},
		{"answered", func() { j.Answered(join.Kept) }, 0, false},
		{"connected anew", func() { j.Dialed(false, false, now) }, 0, false},
		{"answered again", func() { j.Answered(join.Kept) }, 0, false},
		{"a dial that failed", func() { j.Dialed(true, false, now) }, domain.JoinUnreachable, true},
		{"approved", func() { j.Answered(join.Approved) }, 0, false},
		{"no link for the map", func() { j.MapFailed(false, now) }, domain.JoinUnreachable, true},
		{"a link, no map", func() { j.MapFailed(true, now) }, domain.JoinNoMap, true},
		{"asked again", func() { j.Dialed(false, false, now); j.Answered(join.Approved) }, domain.JoinNoMap, false},
		{"joined", j.Joined, 0, false},
	} {
		now = now.Add(time.Minute)
		step.do()
		p := j.Progress()
		if p.Failure != step.want || p.FailedAt.IsZero() != (step.want == 0) {
			t.Errorf("%s: %v at %v, want %v", step.what, p.Failure, p.FailedAt, step.want)
		}
		if step.at && !p.FailedAt.Equal(now) {
			t.Errorf("%s: at %v, want %v", step.what, p.FailedAt, now)
		}
	}
}

func TestJoiningIsTriedAgainEverMoreRarely(t *testing.T) {
	var j domain.Joining
	for i, want := range []time.Duration{2, 4, 8, 16, 32, 60, 60} {
		if got := j.Failed(); got != want*time.Second {
			t.Errorf("after failure %d: %v, want %v", i+1, got, want*time.Second)
		}
	}
}

func TestJoinRefusals(t *testing.T) {
	link, udp := joinLink(t, 1), []string{linksettings.UDP}
	for name, tc := range map[string]struct {
		r          domain.JoinRequest
		transports []string
		want       error
	}{
		"no link":                   {domain.JoinRequest{Link: "https://example.net/", LAN: true}, udp, domain.ErrBadLink},
		"both off":                  {domain.JoinRequest{Link: link, KillSwitch: true}, udp, domain.ErrNothingAsked},
		"no name":                   {domain.JoinRequest{Link: link, LAN: true, Name: "Ann's laptop"}, udp, domain.ErrBadJoinName},
		"a transport not listed":    {domain.JoinRequest{Link: link, LAN: true}, []string{linksettings.Reality}, domain.ErrConfigDiffers},
		"no transport listed":       {domain.JoinRequest{Link: link, LAN: true}, []string{}, domain.ErrConfigDiffers},
		"a transport that's listed": {domain.JoinRequest{Link: link, LAN: true, Name: "laptop"}, udp, nil},
		"no config":                 {domain.JoinRequest{Link: link, Tunnel: true}, nil, nil},
	} {
		if j, err := (*domain.Joining)(nil).Join(tc.r, tc.transports, nil, freshKeys()); !errors.Is(err, tc.want) || (j == nil) != (tc.want != nil) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	parsed, err := join.ParseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	in := domain.Spaces{{ID: parsed.Space}}
	for transport, want := range map[string]error{linksettings.UDP: domain.ErrAlreadyInSpace, linksettings.Reality: domain.ErrConfigDiffers} {
		if _, err := (*domain.Joining)(nil).Join(domain.JoinRequest{Link: link, LAN: true}, []string{transport}, in, freshKeys()); !errors.Is(err, want) {
			t.Errorf("in the space, with %s listed: %v, want %v", transport, err, want)
		}
	}
}

// The same link goes on while it is under way, and after its end is asked by again as the
// machine the server may know; another link is another machine's.
func TestJoiningAgain(t *testing.T) {
	r, keys := domain.JoinRequest{Link: joinLink(t, 1), LAN: true}, freshKeys()
	first, err := (*domain.Joining)(nil).Join(r, nil, nil, keys)
	if err != nil {
		t.Fatal(err)
	}
	first.Ask(linkUntil.Add(-time.Hour))
	first.Answered(join.Kept)
	r.Tunnel = true
	if again, err := first.Join(r, nil, nil, freshKeys()); err != nil || again != first {
		t.Errorf("under way, it isn't gone on with: %v", err)
	}
	for range 3 {
		first.Dialed(true, true, linkUntil)
	}
	if again, err := first.Join(r, nil, nil, freshKeys()); err != nil || again == first || again.Record() != (domain.JoinRecord{JoinRequest: r, JoinKeys: keys, Kept: true}) || again.Progress().State != domain.JoinConnecting {
		t.Errorf("after its end: %v, %+v", err, again.Progress())
	}
	other := domain.JoinRequest{Link: joinLink(t, 2), LAN: true}
	if j, err := first.Join(other, nil, nil, freshKeys()); err != nil || j.Record().JoinKeys == keys || j.Record().Kept {
		t.Errorf("another link is asked by as the machine of the first: %v", err)
	}
	first.Joined()
	if _, err := first.Join(other, nil, nil, freshKeys()); !errors.Is(err, domain.ErrAlreadyInSpace) {
		t.Errorf("joined: %v", err)
	}
}
