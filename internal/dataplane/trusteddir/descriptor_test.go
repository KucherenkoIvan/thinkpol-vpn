//go:build unix || windows

package trusteddir

import "testing"

const (
	system         = "S-1-5-18"
	administrators = "S-1-5-32-544"
	users          = "S-1-5-32-545"
	authenticated  = "S-1-5-11"
	creatorOwner   = "S-1-3-0"
	person         = "S-1-5-21-1-2-3-1001"

	full    = 0x1f01ff
	modify  = 0x1301bf
	read    = 0x1200a9
	inherit = 0x03 // OBJECT_INHERIT_ACE, CONTAINER_INHERIT_ACE
)

func ours(more ...ace) descriptor {
	return descriptor{owner: administrators, aces: append([]ace{
		{mask: full, flags: inherit, sid: system},
		{mask: full, flags: inherit, sid: administrators},
	}, more...)}
}

func TestWhoCanChangeAWindowsDirectory(t *testing.T) {
	for _, tc := range []struct {
		name      string
		d         descriptor
		last, way bool // accepted as the directory itself, on the way to it
	}{
		{"what this package makes", ours(), true, true},
		{"readable by users", ours(ace{mask: read, flags: inherit, sid: users}), true, true},
		// C:\ as Windows makes it: anyone signed in may add a directory, and
		// what they add is theirs.
		{"a drive's root", descriptor{owner: trusted[2], aces: []ace{
			{mask: full, flags: inherit, sid: administrators}, {mask: full, flags: inherit, sid: system},
			{mask: read, flags: inherit, sid: users},
			{mask: modify, flags: inherit | inheritOnly, sid: authenticated}, {mask: 0x4, sid: authenticated},
		}}, false, true},
		{"ProgramData", descriptor{owner: system, aces: []ace{
			{mask: full, flags: inherit, sid: system}, {mask: full, flags: inherit, sid: administrators},
			{mask: genericAll, flags: inherit | inheritOnly, sid: creatorOwner},
			{mask: read, flags: inherit, sid: users}, {mask: 0x116, flags: 0x02, sid: users},
		}}, false, true},
		{"a user's directory", descriptor{owner: person, aces: ours().aces}, false, false},
		{"no access list", descriptor{owner: system, noDACL: true}, false, false},
		{"an empty access list", descriptor{owner: system}, true, true},
		{"users may modify", ours(ace{mask: modify, sid: users}), false, false},
		{"users may modify what is made inside", ours(ace{mask: modify, flags: inherit | inheritOnly, sid: users}), false, true},
		{"a denial grants nothing", ours(ace{kind: denyACE, mask: full, sid: users}), true, true},
		{"an entry of an unknown kind", ours(ace{kind: 9, mask: read, sid: users}), false, false},

		{"add a file", ours(ace{mask: 0x2, sid: person}), false, true},
		{"add a directory", ours(ace{mask: 0x4, sid: person}), false, true},
		{"write its extended attributes", ours(ace{mask: 0x10, sid: person}), false, true},
		{"write its attributes", ours(ace{mask: 0x100, sid: person}), false, true},
		{"generic write", ours(ace{mask: 0x40000000, sid: person}), false, true},
		{"remove what is in it", ours(ace{mask: 0x40, sid: person}), false, false},
		{"rename it", ours(ace{mask: 0x10000, sid: person}), false, false},
		{"rewrite its access list", ours(ace{mask: 0x40000, sid: person}), false, false},
		{"take it over", ours(ace{mask: 0x80000, sid: person}), false, false},
		{"generic all", ours(ace{mask: 0x10000000, sid: person}), false, false},
	} {
		if err := tc.d.check(true); (err == nil) != tc.last {
			t.Errorf("%s, as the directory itself: %v", tc.name, err)
		}
		if err := tc.d.check(false); (err == nil) != tc.way {
			t.Errorf("%s, on the way: %v", tc.name, err)
		}
	}
}
