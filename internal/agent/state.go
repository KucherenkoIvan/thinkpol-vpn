package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

// A node's files are in four places, each wiped for its own reason
// (docs/design/configuration.md "Four places"):
//
//	config.json     the node owner's settings (Config.ConfigPath)
//	<data>/space/   what makes it a node of its space (PRD S1):
//	  node.key        its id and private keys
//	  space.pub       the space's public keys: what every map is verified against
//	  map.bin         the latest map: only the node's own section is readable
//	  p2p.json        how p2p links were last reached, used for a day (P2PFile)
//	  seeds/          a server's lists as provisioned, named as the cache's
//	<data>/preferences.pb  the member's choices on a device (PreferencesFile)
//	<data>/join.json       a link this machine joins its space by, until it has (JoinFile)
//	<data>/crash-trace     a device's service's stderr: its last run's crash (CrashTraceFile)
//	<data>/plugins/        the transports' programs that `thinkpol plugin add` installed (PluginDir)
//	<cache>/blobs/  a device's lists, each in a file named by its SHA-256 (hex)
//
// `thinkpol up` writes only map.bin (a newer map from a peer; elsewhere if
// Config.MapFile says so), p2p.json, preferences.pb and, on a device, blobs/; the service
// manager writes crash-trace. A server keeps what it fetches in its workers' memory
// alone. No pid, lock or log file there or anywhere else on disk (locks are on /run, a
// tmpfs; macOS has none: /private/var/db).
//
// Every place and every file must be owned by the node's user (or root) and
// writable by nobody else, on the way there too, and is never a symlink: whoever
// could replace space.pub would decide which maps the node takes, and whoever could
// replace map.bin could put back an older signed map, which the node takes at its
// next start and runs until a peer hands it the newer one (a running node refuses
// anything older than what it has, a starting one has only the file). Nobody else may read the files,
// space/ or blobs/; plugins/ everybody may.
const (
	SpaceDir    = "space"
	NodeKeyFile = "node.key"
	TrustFile   = "space.pub"
	MapFileName = "map.bin"
	P2PFile     = "p2p.json"
	SeedDir     = "seeds"
	BlobDir     = "blobs"
)

const keyFileLimit = 4 << 10

// neverOnANode are files a space's admin keeps: a node holding one could sign its
// space's maps, or connect as any node.
var neverOnANode = []string{"space.key", "recovery.key", "link-secrets.json"}

// State is what a node runs from, checked: Map is verified.
type State struct {
	Keys    NodeKeys
	Trust   netmap.Trust
	Map     *netmap.Map
	Section netmap.Section
	// rejected is what Prepare cut from Section (Allowed.narrow); LoadState
	// cuts nothing.
	rejected []Rejected
	// mismatch is Prepare's too (isolationMismatch).
	mismatch bool
	// mapFile is what was read at MapPath, for noticing a change.
	MapPath string
	mapFile os.FileInfo
	// Unexpected entries of the data directory and space/ are reported, not used.
	Unexpected []string
	// Removed: Map is valid but has no section for the node (Section is
	// empty).
	Removed bool
	// OwnMapUnused: MapPath is elsewhere but space/ holds a map.bin too.
	OwnMapUnused bool
	Preferences  *preferencesv1.Preferences
}

// LoadState reads and checks what a node located by cfg runs from, and changes
// nothing. A valid map without a section for the node is no error: State.Removed is
// set.
func LoadState(cfg Config) (State, error) {
	var st State
	data, err := openTrustedDir(cfg.DataDir)
	if err != nil {
		return st, fmt.Errorf("data directory: %w", err)
	}
	defer func() { _ = data.Close() }()
	if err := st.checkNames(data, cfg.namesIn(data.path)...); err != nil {
		return st, err
	}
	if st.Preferences, err = readPreferences(data); err != nil {
		return st, err
	}
	lists := cfg.seedDir()
	if !cfg.ClosedOff() {
		lists = cfg.blobDir()
	}
	// Checked here for the node's owner to hear of it: a running node only logs a
	// list it can't read or store.
	if d, err := openPrivateDir(lists); err == nil {
		_ = d.Close()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return st, err
	}

	space, err := openPrivateDir(cfg.spaceDir())
	if err != nil {
		return st, fmt.Errorf("space directory: %w", err)
	}
	defer func() { _ = space.Close() }()
	if err := st.checkNames(space, NodeKeyFile, TrustFile, MapFileName, P2PFile, SeedDir); err != nil {
		return st, err
	}
	b, _, err := space.read(NodeKeyFile, keyFileLimit)
	if err != nil {
		return st, err
	}
	if st.Keys, err = parseNodeKeys(filepath.Join(space.path, NodeKeyFile), b); err != nil {
		return st, err
	}
	if b, _, err = space.read(TrustFile, keyFileLimit); err != nil {
		return st, err
	}
	if st.Trust, err = parseTrust(filepath.Join(space.path, TrustFile), b); err != nil {
		return st, err
	}

	mapPath, own := cfg.MapPath(), filepath.Join(cfg.spaceDir(), MapFileName)
	if _, err := os.Lstat(own); err == nil {
		st.OwnMapUnused = !samePath(own, mapPath)
	}
	st.MapPath = mapPath
	envelope, fi, err := readMap(mapPath)
	if err != nil {
		return st, err
	}
	st.mapFile = fi
	// Said at a start only: a running node that refuses such a map keeps its own and
	// needs just a map it reads.
	apart := func(err error) error {
		return fmt.Errorf("%s: %w; the map and this binary are from releases that can't read each other's maps: stop the node, replace the binary and the map together, start it", mapPath, err)
	}
	st.Map, err = netmap.Verify(envelope, st.Trust)
	if errors.Is(err, netmap.ErrUnsupportedFormat) {
		return st, apart(err)
	}
	if err != nil {
		return st, fmt.Errorf("%s is not a valid map of space %v: %w", mapPath, st.Trust.SpaceID, err)
	}
	st.Section, err = openSection(st.Map, st.Keys)
	if errors.Is(err, netmap.ErrNotRecipient) {
		st.Removed = true
		return st, nil
	}
	if errors.Is(err, netmap.ErrUnsupportedFormat) {
		return st, apart(err)
	}
	if err != nil {
		return st, fmt.Errorf("%s: %w", mapPath, err)
	}
	return st, nil
}

// namesIn is what belongs in the data directory: on Windows the other places do
// too.
func (c Config) namesIn(dataDir string) []string {
	names := []string{SpaceDir, PreferencesFile, CrashTraceFile, JoinFile, PluginDir}
	for _, p := range []string{c.ConfigPath, c.CacheDir, HostLockDir()} {
		if filepath.Dir(p) == dataDir {
			names = append(names, filepath.Base(p))
		}
	}
	return names
}

func (st *State) checkNames(d *trustedDir, known ...string) error {
	names, err := d.names()
	if err != nil {
		return err
	}
	for _, name := range names {
		path := filepath.Join(d.path, name)
		switch {
		case slices.Contains(neverOnANode, name):
			return &ConfigError{fmt.Errorf("%s: a space's private keys have no place on a node; remove the file and keep it where maps are built", path)}
		case !slices.Contains(known, name):
			st.Unexpected = append(st.Unexpected, path)
		}
	}
	return nil
}

func samePath(a, b string) bool {
	a, errA := filepath.Abs(a)
	b, errB := filepath.Abs(b)
	return errA == nil && errB == nil && a == b
}

// openSection's ErrNotRecipient means the node was removed from the space.
func openSection(m *netmap.Map, keys NodeKeys) (netmap.Section, error) {
	s, err := m.Open(keys.Map)
	if errors.Is(err, netmap.ErrNotRecipient) {
		return netmap.Section{}, fmt.Errorf("map version %d has no section for this node's key: %w", m.Header().Version, err)
	}
	if err != nil {
		return netmap.Section{}, fmt.Errorf("map version %d: %w", m.Header().Version, err)
	}
	if s.Node.ID != keys.ID {
		return netmap.Section{}, fmt.Errorf("map version %d: the section for this node's key is node %v's, the key file says %v", m.Header().Version, s.Node.ID, keys.ID)
	}
	return s, nil
}

// readMap checks the map file and its directory as any other place's.
func readMap(path string) ([]byte, os.FileInfo, error) {
	d, err := openTrustedDir(filepath.Dir(path))
	if err != nil {
		return nil, nil, fmt.Errorf("the map's directory: %w", err)
	}
	defer func() { _ = d.Close() }()
	return d.read(filepath.Base(path), netmap.MaxEnvelopeSize)
}

// mapChanged only decides whether to read: readMap checks what is read.
func mapChanged(old os.FileInfo, path string) (bool, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if old == nil {
		return true, nil
	}
	return !os.SameFile(old, fi) || fi.Size() != old.Size() || !fi.ModTime().Equal(old.ModTime()), nil
}
