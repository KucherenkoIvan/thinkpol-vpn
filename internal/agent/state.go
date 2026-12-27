package agent

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Where the files are that make a machine a node of its space ([folder]).
const (
	SpaceDir          = folder.SpaceDir
	NodeKeyFile       = folder.NodeKeyFile
	TrustFile         = folder.TrustFile
	MapFileName       = folder.MapFileName
	ConnectRecordFile = folder.ConnectRecordFile
)

// BlobDir, in the cache, has a device's lists.
const BlobDir = "blobs"

type (
	NodeKeys = keyfile.NodeKeys
	// ConfigError is a configuration `thinkpol up` can't run with. The command
	// exits with EX_CONFIG (78).
	ConfigError = folder.ConfigError
)

// choiceStore keeps the member's choices. Change stores the ones in change beside the
// others, or changes nothing.
type choiceStore interface {
	Get() domain.Choices
	Change(change domain.Choices) error
}

// mapFile is the map's, for one caller at a time. Changed is nil while the file is the one
// it gave last, unless forced.
type mapFile interface {
	Path() string
	Read() ([]byte, error)
	Changed(forced bool) ([]byte, error)
	Write(envelope []byte) error
}

// State is what a node runs from, checked: Map is verified.
type State struct {
	Keys  NodeKeys
	Trust netmap.Trust
	Map   *netmap.Map
	// Section is empty if Map has none for the node.
	Section netmap.Section
	// Unexpected and OwnMapUnused are folder.Contents'.
	Unexpected   []string
	OwnMapUnused bool

	mapFile mapFile
	choices choiceStore
}

// LoadState reads and checks what a node located by cfg runs from, and changes
// nothing. A valid map without a section for the node is no error.
func LoadState(cfg Config) (State, error) {
	lists := cfg.folder().Seeds()
	if !cfg.ClosedOff() {
		lists = cfg.blobDir()
	}
	c, err := cfg.folder().Load(lists, cfg.othersIn(filepath.Clean(cfg.DataDir))...)
	if err != nil {
		return State{}, err
	}
	st := State{Keys: c.Keys, Trust: c.Trust, Unexpected: c.Unexpected, OwnMapUnused: c.OwnMapUnused, mapFile: c.MapFile, choices: c.Choices}
	st.Map, st.Section, err = openMap(c.Map, c.Trust, c.Keys)
	// Its errors are for a start: a running node that refuses such a map keeps its
	// own and needs just a map it reads.
	switch path := cfg.MapPath(); {
	case err == nil, errors.Is(err, netmap.ErrNotRecipient):
		return st, nil
	case errors.Is(err, netmap.ErrUnsupportedFormat):
		return st, fmt.Errorf("%s: %w; the map and this binary are from releases that can't read each other's maps: stop the node, replace the binary and the map together, start it", path, err)
	case st.Map == nil:
		return st, fmt.Errorf("%s is not a valid map of space %v: %w", path, st.Trust.SpaceID, err)
	default:
		return st, fmt.Errorf("%s: %w", path, err)
	}
}

// othersIn is what belongs in the data directory besides the space's: on Windows the other
// places do too.
func (c Config) othersIn(dataDir string) []string {
	names := []string{CrashTraceFile, PluginDir}
	for _, p := range []string{c.ConfigPath, c.CacheDir, HostLockDir()} {
		if filepath.Dir(p) == dataDir {
			names = append(names, filepath.Base(p))
		}
	}
	return names
}

// InstallSpace copies a node's key, trust file and map from a directory someone
// handed over to cfg's space directory, made as a node takes it. It checks that
// they belong together first, so a wrong file replaces no good one.
func InstallSpace(cfg Config, from string) error {
	s, err := folder.ReadHanded(from)
	if err != nil {
		return err
	}
	if _, _, err := openMap(s.Map, s.Trust, s.Keys); err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(from, MapFileName), err)
	}
	return folder.In(cfg.DataDir).Save(s)
}
