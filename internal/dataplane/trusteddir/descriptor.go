//go:build unix || windows

package trusteddir

import (
	"errors"
	"fmt"
	"slices"
)

// descriptor is what a Windows security descriptor says about who may change an
// object. It is judged here, not beside the calls that read it, so its rules are
// tested on every OS.
type descriptor struct {
	owner  string // a SID, as every one here
	noDACL bool   // none at all: everyone may do everything
	aces   []ace
}

type ace struct {
	kind, flags uint8
	mask        uint32
	sid         string // of an allowACE only
}

const (
	allowACE     = 0
	denyACE      = 1
	inheritOnly  = 0x08                       // for what is made inside, not for the object itself
	addAny       = 0x02 | 0x04 | 0x10 | 0x100 // FILE_WRITE_DATA, _APPEND_DATA, _WRITE_EA, _WRITE_ATTRIBUTES
	genericWrite = 0x40000000
	takeOver     = 0x40 | 0x10000 | 0x40000 | 0x80000 | genericAll // FILE_DELETE_CHILD, DELETE, WRITE_DAC, WRITE_OWNER
	genericAll   = 0x10000000
)

// trusted never holds a user, not even an administrator's own account: that user's
// unelevated processes could rewrite what the account owns.
var trusted = []string{
	"S-1-5-18",     // SYSTEM
	"S-1-5-32-544", // Administrators
	"S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464", // TrustedInstaller
}

// check refuses what anyone else owns or can change. On the way to a directory
// (not last) others may add entries, as under a sticky directory on Unix: they
// can't rename or remove ours, and an entry of theirs on the path fails its own
// check.
func (d descriptor) check(last bool) error {
	if !slices.Contains(trusted, d.owner) {
		return fmt.Errorf("owned by %s, not by SYSTEM, Administrators or TrustedInstaller", d.owner)
	}
	if d.noDACL {
		return errors.New("no access list, so everyone can change it")
	}
	refused := uint32(takeOver)
	if last {
		refused |= addAny | genericWrite
	}
	for _, a := range d.aces {
		switch {
		case a.kind == denyACE, a.flags&inheritOnly != 0 && !last:
		case a.kind != allowACE:
			return fmt.Errorf("an access list entry of kind %d, which this can't judge", a.kind)
		case a.mask&refused != 0 && !slices.Contains(trusted, a.sid):
			return fmt.Errorf("%s can change it (rights %#x)", a.sid, a.mask)
		}
	}
	return nil
}
