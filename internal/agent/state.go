package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// The state directory holds exactly what a node needs to run (PRD S1) and nothing
// else:
//
//	node.key   the node's id and private keys in its space (0600)
//	space.pub  the space's id and public keys: what every map is verified against
//	map.bin    the latest map of the space: only the node's own section is readable
//	blobs/     blobs the map names, each in a file named by its SHA-256 (hex)
//	config.json  the operator's settings (ConfigFile)
//	device.json  a member's toggles on a device (DeviceFile), once one was set
//	crash-trace  a device's service's stderr: its last run's crash (CrashTraceFile)
//
// `thinkpol up` writes only device.json there, and on a device blobs/. A server
// only reads blobs/, its seeds: what it fetches stays in its workers' memory. The
// service manager writes crash-trace. No pid, lock or log file there or anywhere
// else on disk (locks are on /run, a tmpfs; macOS has none: /private/var/db).
//
// The directory, the key files, the map and the map's directory must be owned by
// the node's user (or root) and writable by nobody else, and are never symlinks:
// whoever could replace space.pub would decide which maps the node takes, and
// whoever could replace map.bin could put back an older signed map, which the node
// takes at its next start (a running node refuses anything older than what it has,
// a starting one has only the file).
const (
	NodeKeyFile = "node.key"
	TrustFile   = "space.pub"
	MapFileName = "map.bin"
	BlobDir     = "blobs"
)

const keyFileLimit = 4 << 10

// neverOnANode are files a space's admin keeps: a node holding one could
// sign its space's maps.
var neverOnANode = []string{"space.key", "recovery.key"}

// State is what a node runs from, checked: Map is verified.
type State struct {
	Keys    NodeKeys
	Trust   netmap.Trust
	Map     *netmap.Map
	Section netmap.Section
	// leftOut is what Prepare cut from Section (Allowed.narrow); LoadState
	// cuts nothing.
	leftOut []LeftOut
	// mapFile is what was read at MapPath, for noticing a change.
	MapPath string
	mapFile os.FileInfo
	// Unexpected entries of the state directory are reported, not used.
	Unexpected []string
	// Removed: Map is valid but has no section for the node (Section is
	// empty).
	Removed bool
	// OwnMapUnused: MapPath is elsewhere but the state directory holds a
	// map.bin too.
	OwnMapUnused                 bool
	Device                       DeviceSettings
	hasDeviceFile, hasLocalRules bool
}

// LoadState changes nothing. A valid map without a section for the node is no error:
// State.Removed is set.
func LoadState(dir, mapPath string) (State, error) {
	var st State
	d, err := openTrustedDir(dir)
	if err != nil {
		return st, fmt.Errorf("state directory: %w", err)
	}
	defer func() { _ = d.Close() }()
	names, err := d.names()
	if err != nil {
		return st, fmt.Errorf("state directory: %w", err)
	}
	for _, name := range names {
		switch {
		case name == NodeKeyFile, name == TrustFile, name == BlobDir, name == ConfigFile, name == CrashTraceFile:
		case name == DeviceFile:
			st.hasDeviceFile = true
		case name == LocalRulesFile:
			st.hasLocalRules = true
		case name == MapFileName:
			st.OwnMapUnused = !samePath(filepath.Join(dir, MapFileName), mapPath)
		case slices.Contains(neverOnANode, name):
			return st, fmt.Errorf("%s: a space's private key has no place on a node; remove it and keep it where maps are built", filepath.Join(dir, name))
		default:
			st.Unexpected = append(st.Unexpected, name)
		}
	}
	if err := st.loadDevice(d); err != nil {
		return st, err
	}

	data, _, err := d.read(NodeKeyFile, true, keyFileLimit)
	if err != nil {
		return st, err
	}
	if st.Keys, err = parseNodeKeys(filepath.Join(dir, NodeKeyFile), data); err != nil {
		return st, err
	}
	if data, _, err = d.read(TrustFile, false, keyFileLimit); err != nil {
		return st, err
	}
	if st.Trust, err = parseTrust(filepath.Join(dir, TrustFile), data); err != nil {
		return st, err
	}

	st.MapPath = mapPath
	envelope, fi, err := readMap(mapPath)
	if err != nil {
		return st, err
	}
	st.mapFile = fi
	if st.Map, err = netmap.Verify(envelope, st.Trust); err != nil {
		return st, fmt.Errorf("%s is not a valid map of space %v: %w", mapPath, st.Trust.SpaceID, err)
	}
	st.Section, err = openSection(st.Map, st.Keys)
	if errors.Is(err, netmap.ErrNotRecipient) {
		st.Removed = true
		return st, nil
	}
	if errors.Is(err, netmap.ErrUnsupportedFormat) {
		// Said at a start only: a running node that refuses such a map
		// keeps its own and needs just a map it reads.
		return st, fmt.Errorf("%s: %w; the map and this binary are from releases that can't read each other's maps: stop the node, replace the binary and the map together, start it", mapPath, err)
	}
	if err != nil {
		return st, fmt.Errorf("%s: %w", mapPath, err)
	}
	return st, nil
}

// loadDevice prefers DeviceFile: with both files, a start carried rules.local over
// into it and stopped before removing it.
func (st *State) loadDevice(d *trustedDir) error {
	switch {
	case st.hasDeviceFile:
		data, _, err := d.read(DeviceFile, false, deviceFileLimit)
		if err == nil {
			st.Device, err = parseDeviceSettings(data)
		}
		if err != nil {
			return &ConfigError{fmt.Errorf("%s: %w; fix it or remove it (every toggle is then at its default)", filepath.Join(d.path, DeviceFile), err)}
		}
	case st.hasLocalRules:
		data, _, err := d.read(LocalRulesFile, false, deviceFileLimit)
		if err == nil {
			st.Device.Rules, err = parseLocalRules(data)
		}
		if err != nil {
			return &ConfigError{fmt.Errorf("%s: %w; fix it or remove it (the device then follows the space's rules)", filepath.Join(d.path, LocalRulesFile), err)}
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

// readMap applies the state directory's rules to the map file and its directory.
func readMap(path string) ([]byte, os.FileInfo, error) {
	d, err := openTrustedDir(filepath.Dir(path))
	if err != nil {
		return nil, nil, fmt.Errorf("the map's directory: %w", err)
	}
	defer func() { _ = d.Close() }()
	return d.read(filepath.Base(path), false, netmap.MaxEnvelopeSize)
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
