package supervisor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// netSysctls are the root namespace's sysctls, keyed relative to /proc/sys.
// The supervisor's own /proc is it (it runs in the root namespace); tests
// stand in for the kernel.
type netSysctls interface {
	// Read is a sysctl's trimmed value.
	Read(key string) (string, error)
	// Write writes a sysctl.
	Write(key, value string) error
	// Glob matches keys by pattern.
	Glob(pattern string) ([]string, error)
	// ReadOnly reports whether the network sysctls (net/) are mounted
	// read-only, as in a container that isn't privileged.
	ReadOnly() (bool, error)
	// Mode is a sysctl's file mode, which the kernel sets per network
	// namespace for some.
	Mode(key string) (fs.FileMode, error)
}

// procSysFS is the real sysctls: /proc/sys.
type procSysFS struct{ root string }

func (sys procSysFS) Read(key string) (string, error) {
	b, err := os.ReadFile(filepath.Join(sys.root, key))
	if err != nil {
		return "", fmt.Errorf("sysctl %s: %w", key, err)
	}
	return strings.TrimSpace(string(b)), nil
}

// Write writes a sysctl; one whose interface went away meanwhile is nothing
// to write.
func (sys procSysFS) Write(key, value string) error {
	err := os.WriteFile(filepath.Join(sys.root, key), []byte(value), 0)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("sysctl %s: %w", key, err)
	}
	return nil
}

func (sys procSysFS) Mode(key string) (fs.FileMode, error) {
	fi, err := os.Stat(filepath.Join(sys.root, key))
	if err != nil {
		return 0, fmt.Errorf("sysctl %s: %w", key, err)
	}
	return fi.Mode(), nil
}

func (sys procSysFS) Glob(pattern string) ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(sys.root, pattern))
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(matches))
	for i, m := range matches {
		keys[i], _ = filepath.Rel(sys.root, m)
	}
	return keys, nil
}

// forwardingFile records, in Options.RuntimeDir, the forwarding sysctls the
// supervisor changed, so a successor (after a crash) restores them.
const forwardingFile = "forwarding.json"

// rootForwarding turns on the root namespace's forwarding for the families
// the spaces' egress and dials need, and only when it is off: a node that
// forwards already (a container runtime, its own routing) is left alone,
// and its forwarding isn't the supervisor's to confine. What it turned on
// (owned) it confines to the spaces (applyIsolation), turns off again when
// no space needs it any more and on Close, and records in a runtime file, so
// a successor adopts it after a crash.
//
// Turning forwarding on changes other sysctls as a side effect (IPv4 resets
// accept_redirects and every interface's forwarding, IPv6 every interface's
// forwarding), and turning it off resets them again: each family's record
// keeps their earlier values to put back. IPv6 forwarding makes Linux ignore
// router advertisements on interfaces with accept_ra 1, which would cost an
// RA-configured VPS its IPv6 default route; those get accept_ra 2 first. A
// value is put back only if it still holds what the supervisor left there.
//
// Every write is recorded before it is made, so a crash at any point leaves
// a record that names it: the accept_ra values before they are written, the
// switch (with the side values it is about to reset) before it is flipped.
// A record that can't be saved fails the attempt, which puts back what it
// wrote. An accept_ra value that can't be put back stays in the record,
// for the next try or a successor.
type rootForwarding struct {
	mu   sync.Mutex
	sys  netSysctls
	file string
	// fams are what the supervisor changed, IPv4 then IPv6: nil when
	// nothing, and not its forwarding (owned) until Main.Written is set.
	fams [2]*forwardingChange
}

type forwardingChange struct {
	// Main is the family's forwarding switch. Its Written is empty until
	// the switch is about to be written, and again once it is put back
	// with accept_ra values left to put back: such a family is never
	// adopted.
	Main sysctlChange `json:"main"`
	// Side are what writing Main resets (to be set back after Main is);
	// Before what the supervisor changed before it (accept_ra).
	// A Side entry's Written is empty until the switch is written.
	Side   []sysctlChange `json:"side,omitempty"`
	Before []sysctlChange `json:"before,omitempty"`
}

type sysctlChange struct {
	Key      string `json:"key"`
	Original string `json:"original"`
	Written  string `json:"written"`
}

var forwardingKeys = [2]string{"net/ipv4/ip_forward", "net/ipv6/conf/all/forwarding"}

// sideKeys are the sysctls writing a family's forwarding switch resets.
func (f *rootForwarding) sideKeys(fam int) ([]string, error) {
	pattern := []string{"net/ipv4/conf/*/accept_redirects", "net/ipv4/conf/*/forwarding"}
	if fam == 1 {
		pattern = []string{"net/ipv6/conf/*/forwarding"}
	}
	var keys []string
	for _, p := range pattern {
		matches, err := f.sys.Glob(p)
		if err != nil {
			return nil, err
		}
		for _, key := range matches {
			if key != forwardingKeys[fam] {
				keys = append(keys, key)
			}
		}
	}
	return keys, nil
}

// switched reports whether c's switch is the supervisor's: written, or
// about to be.
func (c *forwardingChange) switched() bool { return c != nil && c.Main.Written != "" }

// load adopts the record a predecessor left: the families whose switch
// still holds what it wrote. A family it doesn't adopt (its switch never
// flipped, or turned off since) gets back the accept_ra values that still
// hold what the predecessor wrote; the rest of it isn't the supervisor's
// any more.
func (f *rootForwarding) load(dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.file = filepath.Join(dir, forwardingFile)
	b, err := os.ReadFile(f.file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var rec [2]*forwardingChange
	if err := json.Unmarshal(b, &rec); err != nil {
		return fmt.Errorf("%s: %w", f.file, err)
	}
	var errs []error
	for i, c := range rec {
		if c == nil || c.Main.Key != forwardingKeys[i] {
			continue
		}
		if !f.held(c.Main) {
			var err error
			f.fams[i], err = f.putBackBefore(c)
			errs = append(errs, err)
			continue
		}
		// The predecessor died after flipping the switch and before
		// recording what it reset: those still hold what the switch left,
		// as far as anyone can tell.
		f.recordSide(c)
		f.fams[i] = c
	}
	return errors.Join(append(errs, f.save())...)
}

// save writes the record, or removes it when nothing is the supervisor's.
func (f *rootForwarding) save() error {
	if f.file == "" {
		return nil
	}
	if f.fams == [2]*forwardingChange{} {
		if err := os.Remove(f.file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.Marshal(f.fams)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(f.file), 0o700); err != nil {
		return err
	}
	tmp := f.file + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, f.file)
}

// owned are the families whose forwarding the supervisor turned on.
func (f *rootForwarding) owned() [2]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return [2]bool{f.fams[0].switched(), f.fams[1].switched()}
}

// willOwn are the families the supervisor will own once want is ensured:
// those it owns, and those it is about to turn on. The tables confine them
// before the switch is flipped.
func (f *rootForwarding) willOwn(want [2]bool) [2]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [2]bool
	for i := range out {
		out[i] = f.fams[i].switched()
		if want[i] && !out[i] {
			v, err := f.sys.Read(forwardingKeys[i])
			out[i] = err == nil && v != "1"
		}
	}
	return out
}

// ensure turns forwarding on for the families in want that are off, and
// off for those the supervisor turned on that want no longer has.
func (f *rootForwarding) ensure(want [2]bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	var errs []error
	for i := range want {
		switch {
		case want[i] && !f.fams[i].switched():
			if err := f.enable(i); err != nil {
				errs = append(errs, err)
			}
		case !want[i] && f.fams[i] != nil:
			errs = append(errs, f.restoreFamily(i))
		}
	}
	errs = append(errs, f.save())
	return errors.Join(errs...)
}

func (f *rootForwarding) enable(fam int) error {
	main := forwardingKeys[fam]
	was, err := f.sys.Read(main)
	if err != nil || was == "1" {
		return err
	}
	c := &forwardingChange{Main: sysctlChange{Key: main, Original: was}}
	if left := f.fams[fam]; left != nil {
		// accept_ra values an earlier put-back failed on: those still at
		// 2, which this attempt wants anyway, stay its own.
		c.Before = slices.DeleteFunc(left.Before, func(s sysctlChange) bool { return !f.held(s) })
	}
	f.fams[fam] = c
	// undo puts back the accept_ra values this attempt wrote, or they'd
	// outlive it, and gives the family up: before the switch is flipped
	// nothing else is the supervisor's, and a switch at 1 now is someone
	// else's, left alone. The caller's save drops the family's record, or
	// keeps what couldn't be put back.
	undo := func(err error) error {
		left, perr := f.putBackBefore(c)
		f.fams[fam] = left
		return errors.Join(err, perr)
	}
	if fam == 1 {
		dirs, err := f.sys.Glob("net/ipv6/conf/*")
		if err != nil {
			return undo(err)
		}
		for _, d := range dirs {
			dev := filepath.Base(d)
			if dev == "all" || strings.HasPrefix(dev, LinkPrefix) {
				continue
			}
			key := "net/ipv6/conf/" + dev + "/accept_ra"
			if v, err := f.sys.Read(key); err == nil && v == "1" {
				c.Before = append(c.Before, sysctlChange{Key: key, Original: "1", Written: "2"})
			}
		}
		if len(c.Before) > 0 {
			if err := f.save(); err != nil {
				return undo(err)
			}
		}
		for _, s := range c.Before {
			if err := f.sys.Write(s.Key, s.Written); err != nil {
				return undo(err)
			}
		}
	}
	keys, err := f.sideKeys(fam)
	if err != nil {
		return undo(err)
	}
	for _, k := range keys {
		// Every one, changed or not: writing the switch back resets them
		// all again.
		if v, err := f.sys.Read(k); err == nil && v != "" {
			c.Side = append(c.Side, sysctlChange{Key: k, Original: v})
		}
	}
	c.Main.Written = "1"
	if err := f.save(); err != nil {
		return undo(err)
	}
	if err := f.sys.Write(main, "1"); err != nil {
		return undo(&sysctlError{key: main, value: was, need: "1", set: "1", err: err})
	}
	f.recordSide(c)
	return nil
}

// recordSide sets the Written of c's Side entries that have none to what
// they hold now; one that can't be read is dropped, nothing to put back.
func (f *rootForwarding) recordSide(c *forwardingChange) {
	for i, s := range c.Side {
		if s.Written != "" {
			continue
		}
		if v, err := f.sys.Read(s.Key); err == nil {
			c.Side[i].Written = v
		} // unreadable: dropped below
	}
	c.Side = slices.DeleteFunc(c.Side, func(s sysctlChange) bool { return s.Written == "" })
}

// putBackBefore puts back c's accept_ra values that still hold what the
// supervisor wrote. What it returns is what is left of c: nil, or the
// entries whose write failed, under a switch that isn't the supervisor's
// (never adopted), to be tried again.
func (f *rootForwarding) putBackBefore(c *forwardingChange) (*forwardingChange, error) {
	var failed []sysctlChange
	var errs []error
	for _, s := range c.Before {
		if !f.held(s) {
			continue
		}
		if err := f.sys.Write(s.Key, s.Original); err != nil {
			failed = append(failed, s)
			errs = append(errs, err)
		}
	}
	if len(failed) == 0 {
		return nil, errors.Join(errs...)
	}
	left := &forwardingChange{Main: sysctlChange{Key: c.Main.Key, Original: c.Main.Original}, Before: failed}
	return left, errors.Join(errs...)
}

// restoreFamily puts back what enable changed: the switch, then what writing
// it reset (which the switch's own write resets again), then accept_ra;
// each only if it still holds what the supervisor left there. A switch that
// can't be turned off stays the supervisor's, with all it changed: still to
// be confined (applyIsolation) and recorded for the next try or successor;
// and IPv6's accept_ra stays 2 while its forwarding is on.
func (f *rootForwarding) restoreFamily(fam int) error {
	c := f.fams[fam]
	if c == nil {
		return nil
	}
	side := slices.DeleteFunc(slices.Clone(c.Side), func(s sysctlChange) bool { return !f.held(s) })
	var errs []error
	if f.held(c.Main) {
		if err := f.sys.Write(c.Main.Key, c.Main.Original); err != nil {
			return err
		}
		for _, s := range side {
			errs = append(errs, f.sys.Write(s.Key, s.Original))
		}
	}
	left, err := f.putBackBefore(c)
	f.fams[fam] = left
	return errors.Join(append(errs, err)...)
}

// held reports whether s's sysctl still holds what the supervisor wrote:
// only then is it the supervisor's to put back.
func (f *rootForwarding) held(s sysctlChange) bool {
	v, err := f.sys.Read(s.Key)
	return err == nil && v == s.Written
}

// restore puts back everything the supervisor changed (Close).
func (f *rootForwarding) restore() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	errs := []error{f.restoreFamily(1), f.restoreFamily(0)}
	errs = append(errs, f.save())
	return errors.Join(errs...)
}

// maxFlows is the per-space flow cap: MaxFlowsPerSpace, or a quarter of
// the node's conntrack table.
func maxFlows(opt int, sys netSysctls) int {
	switch {
	case opt < 0:
		return 0
	case opt > 0:
		return opt
	}
	v, err := sys.Read("net/netfilter/nf_conntrack_max")
	n, perr := strconv.Atoi(v)
	if err != nil || perr != nil || n < 4 {
		return 65536
	}
	return n / 4
}
