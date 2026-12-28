package localapi

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/apisocket"
)

func TestPolicy(t *testing.T) {
	p := Policy{Service: "990", Group: "50"}
	for _, tc := range []struct {
		p    Policy
		c    Caller
		want Access
	}{
		{p, Caller{Admin: true, User: "0"}, AccessAdmin},
		{p, Caller{User: "990", Groups: []string{"990"}}, AccessAdmin},
		{p, Caller{User: "1000", Groups: []string{"1000", "50"}}, AccessControl},
		{p, Caller{User: "1001", Groups: []string{"1001", "51"}}, AccessNone},
		{p, Caller{User: "50", Groups: []string{"990"}}, AccessNone},
		{Policy{Service: "990"}, Caller{User: "1000", Groups: []string{"50"}}, AccessNone},
	} {
		if got, _ := tc.p.access(context.Background(), tc.c); got != tc.want {
			t.Errorf("%+v, %+v: got %v, want %v", tc.p, tc.c, got, tc.want)
		}
	}
}

// What each kind of Windows caller gets, by the pipe's rights when it opens the
// pipe and by the policy when it calls.
func TestWhoGetsThroughThePipe(t *testing.T) {
	const (
		system   = "S-1-5-18"
		person   = "S-1-5-21-1-2-3-1001"
		thinkpol = "S-1-5-21-1-2-3-1005"
		users    = "S-1-5-32-545"
		on       = 0x7 // mandatory, enabled by default, enabled
		denyOnly = 0x10
		full     = 0x1f01ff
	)
	// Everyone, Authenticated Users, INTERACTIVE.
	ordinary := []tokenGroup{{"S-1-1-0", on}, {"S-1-5-11", on}, {"S-1-5-4", on}, {users, on}}
	with := func(gs ...tokenGroup) []tokenGroup { return append(slices.Clone(ordinary), gs...) }

	for _, tc := range []struct {
		name   string
		user   string
		groups []tokenGroup
		rights uint64
		access Access
	}{
		{"the service", system, []tokenGroup{{apisocket.Administrators, 0xe}, {"S-1-1-0", on}}, full, AccessAdmin},
		{"an elevated administrator", person, with(tokenGroup{apisocket.Administrators, 0xf}), full, AccessAdmin},
		{"a member", person, with(tokenGroup{thinkpol, on}), apisocket.PipeClientRights, AccessControl},
		{"an administrator's ordinary terminal", person, with(tokenGroup{apisocket.Administrators, denyOnly}), 0, AccessNone},
		{"the same, enabled and deny-only", person, with(tokenGroup{apisocket.Administrators, denyOnly | on}), 0, AccessNone},
		{"the same, a member", person, with(tokenGroup{apisocket.Administrators, denyOnly}, tokenGroup{thinkpol, on}), apisocket.PipeClientRights, AccessControl},
		{"a member with the group disabled", person, with(tokenGroup{thinkpol, 0}), 0, AccessNone},
		{"someone outside the group", person, ordinary, 0, AccessNone},
		{"a remote logon", person, []tokenGroup{{"S-1-1-0", on}, {"S-1-5-2", on}, {"S-1-5-11", on}, {users, on}}, 0, AccessNone},
		{"a guest", "S-1-5-21-1-2-3-501", []tokenGroup{{"S-1-1-0", on}, {"S-1-5-32-546", on}}, 0, AccessNone},
		{"LocalService", "S-1-5-19", []tokenGroup{{"S-1-1-0", on}, {"S-1-5-6", on}, {users, on}}, 0, AccessNone},
		{"NetworkService", "S-1-5-20", []tokenGroup{{"S-1-1-0", on}, {"S-1-5-6", on}, {users, on}}, 0, AccessNone},
		{"anonymous", "S-1-5-7", []tokenGroup{{"S-1-1-0", on}}, 0, AccessNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tokenCaller(tc.user, tc.groups)
			if got := rightsOf(t, pipeSDDL(thinkpol, nil), c); got != tc.rights {
				t.Errorf("rights %#x, want %#x", got, tc.rights)
			}
			// The service's own uid is NewPolicy's on Windows.
			if got, _ := (Policy{Service: "-1", Group: thinkpol}).access(context.Background(), c); got != tc.access {
				t.Errorf("access %v, want %v", got, tc.access)
			}
			// With no group, only administrators get anything.
			wantRights, wantAccess := tc.rights, tc.access
			if tc.access != AccessAdmin {
				wantRights, wantAccess = 0, AccessNone
			}
			if got := rightsOf(t, pipeSDDL("", nil), c); got != wantRights {
				t.Errorf("no group: rights %#x, want %#x", got, wantRights)
			}
			if got, _ := (Policy{Service: "-1"}).access(context.Background(), c); got != wantAccess {
				t.Errorf("no group: access %v, want %v", got, wantAccess)
			}
		})
	}
	if apisocket.PipeClientRights&0x4 != 0 {
		t.Error("the group may create instances of the pipe: any member could pose as the service")
	}
}

type groupNow struct {
	members []string
	err     error
}

func (g *groupNow) Members() ([]string, error) { return g.members, g.err }

// A token has the groups of when its user signed in: who was added since gets in, and
// who was taken out doesn't, whatever the token says.
func TestTheGroupsMembersAreThoseOfNow(t *testing.T) {
	const thinkpol, added, removed, team = "S-1-5-21-1-1005", "S-1-5-21-1-1001", "S-1-5-21-1-1002", "S-1-5-21-1-1100"
	g := &groupNow{members: []string{added, team}}
	p := Policy{Service: "-1", Group: thinkpol, Members: g}
	for _, tc := range []struct {
		name string
		c    Caller
		want Access
	}{
		{"added since", Caller{User: added}, AccessControl},
		{"taken out since", Caller{User: removed, Groups: []string{thinkpol}}, AccessNone},
		{"in a group that is in it", Caller{User: "S-1-5-21-1-1003", Groups: []string{team}}, AccessControl},
		{"an administrator", Caller{Admin: true}, AccessAdmin},
	} {
		if got, err := p.access(context.Background(), tc.c); got != tc.want || err != nil {
			t.Errorf("%s: %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	if got := rightsOf(t, pipeSDDL(thinkpol, g.members), Caller{User: added}); got != apisocket.PipeClientRights {
		t.Errorf("added since: rights %#x to the pipe", got)
	}
	g.members, g.err = []string{added}, context.DeadlineExceeded
	if got, err := p.access(context.Background(), Caller{User: added, Groups: []string{thinkpol}}); got != AccessNone || err == nil {
		t.Errorf("with the group not read: %v, %v", got, err)
	}
}

var (
	// Owned by Administrators, the DACL protected and nothing but allow entries.
	pipeDescriptor = regexp.MustCompile(`^O:BAD:P((?:\(A;;\w+;;;[\w-]+\))+)$`)
	allowEntry     = regexp.MustCompile(`\(A;;(\w+);;;([\w-]+)\)`)
)

// rightsOf is what sddl allows c, as Windows counts it: the entries for its user
// and its enabled groups together.
func rightsOf(t *testing.T, sddl string, c Caller) uint64 {
	t.Helper()
	m := pipeDescriptor.FindStringSubmatch(sddl)
	if m == nil {
		t.Fatalf("%s: not in the form this test reads", sddl)
	}
	var rights uint64
	for _, e := range allowEntry.FindAllStringSubmatch(m[1], -1) {
		mask, sid := e[1], e[2]
		if long, ok := map[string]string{"SY": "S-1-5-18", "BA": apisocket.Administrators}[sid]; ok {
			sid = long
		}
		if mask == "FA" {
			mask = "0x1f01ff"
		}
		n, err := strconv.ParseUint(mask, 0, 32)
		if err != nil {
			t.Fatal(err)
		}
		if sid == c.User || slices.Contains(c.Groups, sid) {
			rights |= n
		}
	}
	return rights
}
