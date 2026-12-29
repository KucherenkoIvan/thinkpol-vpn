// Package folder reads and writes the files that make a machine a node of its space, and
// nobody else does. Protobuf and the files' texts stay in here.
//
// They are in the data directory, beside three other places, each wiped for its own
// reason (docs/design/configuration.md "Four places"):
//
//	<data>/space/   what makes the machine a node of its space (PRD S1):
//	  node.key        its id and private keys
//	  space.pub       the space's public keys: what every map is verified against
//	  map.bin         the latest map: only the node's own section is readable
//	  p2p.json        how p2p links were last reached, used for a day ([LinkMemory])
//	  seeds/          a server's lists as provisioned, named as the cache's
//	  preferences.pb  the member's choices for this space on a device ([Choices])
//	<data>/spaces/<space id>/  the same of a space that isn't active
//	<data>/active          the id of the space to go on in, until the next start did
//	                       ([Folder.PutInPlace])
//	<data>/preferences.pb  the member's choices for the device: kill switch, allow local
//	                       network, connect on boot
//	<data>/join.json       a link this machine joins its space by, or the keys it was
//	                       given to begin one, until it is in
//	<data>/join-stopped.json  what join.json was when its member stopped joining: the link
//	                       is this machine's alone, by these keys, until the first start after
//	                       its end or the next join.json
//	<data>/left/           what space/ was, from leaving until the next start removes it
//	<cache>/blobs/<space id>/  a device's lists, each in a file named by its SHA-256 (hex) ([Cache])
//
// The node owner's config.json is elsewhere, and the data directory has two more that
// aren't of the space: crash-trace (package crashtrace) and plugins/ (package plugins).
//
// `thinkpol up` writes only map.bin (a newer map from a peer; elsewhere if
// the node's configuration says so), p2p.json, preferences.pb and, on a device, blobs/;
// while it joins, also join.json, and node.key and space.pub once it is in. The
// service manager writes crash-trace. A server keeps what it fetches in its workers'
// memory alone. No pid, lock or log file there or anywhere else on disk (locks are on
// /run, a tmpfs; macOS has none: /private/var/db). The connect record ([ConnectRecord])
// is beside the host's lock.
//
// Every place and every file must be owned by the node's user (or root) and
// writable by nobody else, on the way there too, and is never a symlink ([Dir]): whoever
// could replace space.pub would decide which maps the node takes, and whoever could
// replace map.bin could put back an older signed map, which the node takes at its
// next start and runs until a peer hands it the newer one (a running node refuses
// anything older than what it has, a starting one has only the file). Nobody else may read
// the files, space/ or blobs/; plugins/ everybody may. A file that breaks this is a
// [ConfigError]. One that doesn't read is an error too, never taken for a missing one.
//
// A write goes to a new file, which is flushed and renamed: a crash leaves the old file or
// the new one.
//
// A server only reads its seeds, when it sends them to a worker ([Folder.ReadSeeds]): it
// uses no list itself and fetches the set again after a restart. A device needs its lists
// from the moment it starts, before any peer is reachable, so it caches them with an index
// of their names; the previous version of a list stays until its successor is verified, and
// a list goes once the map stops naming it. Either way they are public lists the map names
// by hash, checked against it whenever they are read.
package folder

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const (
	SpaceDir    = "space"
	SpacesDir   = "spaces"
	NodeKeyFile = "node.key"
	TrustFile   = "space.pub"
	MapFileName = "map.bin"

	PreferencesFile = "preferences.pb"
	JoinFile        = "join.json"
	StoppedJoinFile = "join-stopped.json"
	ActiveFile      = "active"
	P2PFile         = "p2p.json"
	SeedDir         = "seeds"
)

const keyFileLimit = 4 << 10

// neverOnANode are files a space's admin keeps: a node holding one could sign its
// space's maps, or connect as any node.
var neverOnANode = []string{"space.key", "recovery.key", "link-secrets.json"}

// ConfigError is what a node can't run from as it is, until somebody mends it.
type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return e.Err.Error() }
func (e *ConfigError) Unwrap() error { return e.Err }

// Folder locates a node's files.
type Folder struct {
	// Data is the data directory, Map the map's file: the node's owner may have it
	// elsewhere than in space/.
	Data, Map string
	// other is the space's directory in Data where it isn't space/.
	other string
}

// In is the folder that has every file in the data directory.
func In(data string) Folder {
	return Folder{Data: data, Map: filepath.Join(data, SpaceDir, MapFileName)}
}

func (f Folder) space() string { return filepath.Join(f.Data, cmp.Or(f.other, SpaceDir)) }

// Seeds is where whoever provisions a server puts its lists.
func (f Folder) Seeds() string { return filepath.Join(f.space(), SeedDir) }

// Space is what makes a machine a node of its space. Map is the envelope, unchecked.
type Space struct {
	Keys  keyfile.NodeKeys
	Trust netmap.Trust
	Map   []byte
}

// Contents are what a node starts from.
type Contents struct {
	Space
	MapFile *MapFile
	Choices *Choices
	// Unexpected entries of the data directory and space/ are reported, not used.
	Unexpected []string
	// OwnMapUnused: the map is elsewhere but space/ holds a map.bin too.
	OwnMapUnused bool
}

// Load changes nothing. lists is the directory the node's lists are in, checked here for the
// node's owner to hear of it: a running node only logs a list it can't read or store.
// others are the names of what else belongs in the data directory.
func (f Folder) Load(lists string, others ...string) (Contents, error) {
	var c Contents
	data, err := OpenDir(f.Data)
	if err != nil {
		return c, fmt.Errorf("data directory: %w", err)
	}
	defer func() { _ = data.Close() }()
	if err := c.checkNames(data, append(others, SpaceDir, SpacesDir, PreferencesFile, JoinFile, StoppedJoinFile, ActiveFile)...); err != nil {
		return c, err
	}
	if c.Choices, err = f.readChoices(); err != nil {
		return c, err
	}
	if d, err := OpenPrivateDir(lists); err == nil {
		_ = d.Close()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return c, err
	}

	space, err := OpenPrivateDir(f.space())
	if err != nil {
		return c, fmt.Errorf("space directory: %w", err)
	}
	defer func() { _ = space.Close() }()
	if err := c.checkNames(space, NodeKeyFile, TrustFile, MapFileName, P2PFile, PreferencesFile, SeedDir); err != nil {
		return c, err
	}
	b, _, err := space.Read(NodeKeyFile, keyFileLimit)
	if err != nil {
		return c, err
	}
	if c.Keys, err = keyfile.ParseNodeKeys(filepath.Join(space.path, NodeKeyFile), b); err != nil {
		return c, err
	}
	if c.Trust, err = space.trust(); err != nil {
		return c, err
	}
	own := filepath.Join(space.path, MapFileName)
	if _, err := os.Lstat(own); err == nil {
		c.OwnMapUnused = !samePath(own, f.Map)
	}
	c.MapFile = f.MapFile()
	c.Map, err = c.MapFile.Changed(true)
	return c, err
}

func (d *Dir) trust() (netmap.Trust, error) {
	b, _, err := d.Read(TrustFile, keyFileLimit)
	if err != nil {
		return netmap.Trust{}, err
	}
	return keyfile.ParseTrust(filepath.Join(d.path, TrustFile), b)
}

func (c *Contents) checkNames(d *Dir, known ...string) error {
	names, err := d.Names()
	if err != nil {
		return err
	}
	for _, name := range names {
		path := filepath.Join(d.path, name)
		switch {
		case slices.Contains(neverOnANode, name):
			return &ConfigError{fmt.Errorf("%s: a space's private keys have no place on a node; remove the file and keep it where maps are built", path)}
		case !slices.Contains(known, name):
			c.Unexpected = append(c.Unexpected, path)
		}
	}
	return nil
}

func samePath(a, b string) bool {
	a, errA := filepath.Abs(a)
	b, errB := filepath.Abs(b)
	return errA == nil && errB == nil && a == b
}

// Save makes the machine a node of s, the map last: until it is there, a start is no
// node's.
func (f Folder) Save(s Space) error {
	for _, file := range []struct {
		path string
		data []byte
	}{
		{filepath.Join(f.space(), NodeKeyFile), s.Keys.Text()}, {filepath.Join(f.space(), TrustFile), keyfile.TrustText(s.Trust)}, {f.Map, s.Map},
	} {
		if err := write(file.path, file.data); err != nil {
			return err
		}
	}
	return nil
}

// write makes the directory too.
func write(path string, data []byte) error {
	d, err := MakeDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Write(filepath.Base(path), data)
}

// remove is nil where there is no such file.
func remove(path string) error {
	d, err := OpenDir(filepath.Dir(path))
	if err == nil {
		err = d.Remove(filepath.Base(path))
		_ = d.Close()
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// ReadHanded reads the three files from a directory somebody handed over, which is nobody's
// to trust yet.
func ReadHanded(dir string) (Space, error) {
	var s Space
	key, err := os.ReadFile(filepath.Join(dir, NodeKeyFile))
	if err != nil {
		return s, err
	}
	if s.Keys, err = keyfile.ParseNodeKeys(filepath.Join(dir, NodeKeyFile), key); err != nil {
		return s, err
	}
	trust, err := os.ReadFile(filepath.Join(dir, TrustFile))
	if err != nil {
		return s, err
	}
	if s.Trust, err = keyfile.ParseTrust(filepath.Join(dir, TrustFile), trust); err != nil {
		return s, err
	}
	s.Map, err = os.ReadFile(filepath.Join(dir, MapFileName))
	return s, err
}
