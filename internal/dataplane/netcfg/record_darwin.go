package netcfg

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// ownerLock is an exclusive flock, which the kernel releases when the process
// dies.
type ownerLock struct{ f *os.File }

func lockOwner(dir *os.File, owner Owner) (*ownerLock, error) {
	f, err := trusteddir.Lock(dir, owner.String()+".lock")
	if errors.Is(err, trusteddir.ErrLocked) {
		return nil, ErrBusy
	}
	if err != nil {
		return nil, err
	}
	return &ownerLock{f: f}, nil
}

func (l *ownerLock) release() error { return l.f.Close() }

func recordName(owner Owner) string { return owner.String() + ".routes" }

// recordHeader is followed by trusteddir's boot line and one route per line:
// the destination, and for a scoped route "scope <interface index>" (an index
// names the same interface for the whole boot).
const recordHeader = "# thinkpol netcfg: routes this owner added (RTF_PROTO2); rewritten on every change"

// readRecord is empty for a record of another boot: LockDir outlives a reboot
// and the routes don't. One writeRecord can't have written is corrupt
// (isCorrupt), not empty.
func readRecord(dir *os.File, name string, boot string) (map[rkey]bool, error) {
	out := make(map[rkey]bool)
	body, err := trusteddir.ReadRecord(dir, name, boot)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, trusteddir.ErrOtherBoot):
		return out, nil
	case errors.Is(err, trusteddir.ErrNoBoot), errors.Is(err, trusteddir.ErrNotRegular), errors.Is(err, unix.ELOOP):
		return nil, corruptRecordError{err, false}
	case err != nil:
		return nil, err
	}
	path := dir.Name() + "/" + name
	sc := bufio.NewScanner(bytes.NewReader(body))
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		k, err := parseRecordLine(line)
		if err != nil {
			// By its number, not its text: errors reach diagnostics.
			return nil, corruptRecordError{fmt.Errorf("%s: bad line %d after the boot line: %v", path, n, err), true}
		}
		out[k] = true
	}
	if err := sc.Err(); err != nil {
		return nil, corruptRecordError{fmt.Errorf("%s: %w", path, err), true}
	}
	return out, nil
}

// corruptRecordError's thisBoot says the boot line named this boot: it was
// corrupted in this boot, whatever its mtime says.
type corruptRecordError struct {
	err      error
	thisBoot bool
}

func (e corruptRecordError) Error() string { return e.err.Error() }
func (e corruptRecordError) Unwrap() error { return e.err }

func isCorrupt(err error) bool {
	var c corruptRecordError
	return errors.As(err, &c)
}

func ofThisBoot(err error) bool {
	var c corruptRecordError
	return errors.As(err, &c) && c.thisBoot
}

// setAsideName is where a corrupt record is kept for a person to look at for
// the rest of the boot.
func setAsideName(owner Owner, boot string) string { return recordName(owner) + ".corrupt-" + boot }

// setAside is only for under owner's lock. renameat(2) replaces a file with a
// file and a directory with an empty directory only, so an earlier one of the
// other kind is removed first. A non-empty directory there stays, and the
// owner fails to start until someone removes it.
func setAside(dir *os.File, owner Owner, boot string) error {
	from, to := recordName(owner), setAsideName(owner, boot)
	err := trusteddir.Rename(dir, from, to)
	if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.EISDIR) || errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
		if trusteddir.RemoveEntry(dir, to) == nil {
			err = trusteddir.Rename(dir, from, to)
		}
	}
	return err
}

// clearSetAside is only for under owner's lock. The routes those records named
// went with their boots. What it can't remove costs only the space, so it
// never fails a start.
func clearSetAside(dir *os.File, owner Owner, boot string) {
	names, _ := trusteddir.Names(dir) // the names read before a failure still go
	prefix, keep := recordName(owner)+".corrupt-", setAsideName(owner, boot)
	for _, n := range names {
		if strings.HasPrefix(n, prefix) && n != keep {
			_ = trusteddir.RemoveEntry(dir, n)
		}
	}
}

// corruptRecord is the corrupt record as Survey reports it; ok is false for
// one from before this boot, as whatever it named went with that boot. Its
// mtime decides only when its content doesn't name this boot: a restore that
// keeps times, or a clock step, must not hide one that does. A failed stat
// reports it, to err on the side of telling.
func corruptRecord(dir *os.File, name, boot string, booted time.Time, why error) (_ CorruptRecord, ok bool) {
	var st unix.Stat_t
	err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return CorruptRecord{}, false
	}
	if why == nil {
		_, why = readRecord(dir, name, boot)
	}
	r := CorruptRecord{Path: dir.Name() + "/" + name}
	if err == nil {
		r.Modified = time.Unix(st.Mtim.Unix())
		if r.Modified.Before(booted) && !ofThisBoot(why) {
			return CorruptRecord{}, false
		}
	}
	r.Reason = "set aside; reads clean now"
	if why != nil {
		r.Reason = reason(why, r.Path)
	}
	return r, true
}

// reason leaves out the path, which the report carries already.
func reason(why error, path string) string {
	var pe *fs.PathError
	if errors.As(why, &pe) && pe.Path == path && why.Error() == pe.Error() {
		return pe.Op + ": " + pe.Err.Error()
	}
	return strings.TrimPrefix(why.Error(), path+": ")
}

// bootTime is the zero time if it can't be read, so that every corrupt record
// is reported.
func bootTime() time.Time {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return time.Time{}
	}
	return time.Unix(tv.Unix())
}

// writeRecord removes the record when owned is empty.
func writeRecord(dir *os.File, name string, boot string, owned map[rkey]bool) error {
	if len(owned) == 0 {
		return trusteddir.Remove(dir, name)
	}
	ks := make([]rkey, 0, len(owned))
	for k := range owned {
		ks = append(ks, k)
	}
	slices.SortFunc(ks, func(a, b rkey) int {
		if c := comparePrefixes(a.dst, b.dst); c != 0 {
			return c
		}
		return a.scope - b.scope
	})
	var b bytes.Buffer
	for _, k := range ks {
		b.WriteString(k.String() + "\n")
	}
	return trusteddir.WriteRecord(dir, name, recordHeader, boot, b.Bytes())
}

// parseRecordLine reads "<prefix>" or "<prefix> scope <index>".
func parseRecordLine(line string) (rkey, error) {
	dst, scope, scoped := strings.Cut(line, " scope ")
	p, err := netip.ParsePrefix(dst)
	if err != nil || p != p.Masked() {
		return rkey{}, errors.New("not a masked prefix")
	}
	k := unscoped(p)
	if scoped {
		if k.scope, err = strconv.Atoi(scope); err != nil || k.scope <= 0 {
			return rkey{}, errors.New("bad scope")
		}
	}
	return k, nil
}
