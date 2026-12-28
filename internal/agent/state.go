package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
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
	choices ports.Choices
}

// LoadState reads and checks what a node located by cfg runs from, and changes
// nothing. A valid map without a section for the node is no error.
func LoadState(cfg Config) (State, error) { return cfg.loadSpace(cfg.folder()) }

func (c Config) loadSpace(f folder.Folder) (State, error) {
	loaded, err := f.Load(c.othersIn(filepath.Clean(c.DataDir))...)
	if err != nil {
		return State{}, err
	}
	lists := []string{f.Seeds()}
	if !c.ClosedOff() {
		lists = []string{c.blobDir(), c.listsOf(loaded.Trust.SpaceID)}
	}
	for _, dir := range lists {
		if err := folder.CheckPrivate(dir); err != nil {
			return State{}, err
		}
	}
	st := State{Keys: loaded.Keys, Trust: loaded.Trust, Unexpected: loaded.Unexpected, OwnMapUnused: loaded.OwnMapUnused, mapFile: loaded.MapFile, choices: loaded.Choices}
	st.Map, st.Section, err = domain.OpenMap(loaded.Map, loaded.Trust, loaded.Keys.Map, loaded.Keys.ID)
	// Its errors are for a start: a running node that refuses such a map keeps its
	// own and needs just a map it reads.
	switch path := f.Map; {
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

// otherSpaces are those that aren't active. One that a start would refuse is unreadable, and
// stops nothing.
func (c Config) otherSpaces(log *slog.Logger) (others domain.Spaces) {
	ids, err := c.folder().Others()
	if err != nil {
		log.Warn("this machine's other spaces can't be read", "err", err)
	}
	for _, id := range ids {
		st, err := c.loadSpace(c.folder().Other(id))
		if err == nil && st.Trust.SpaceID != id {
			err = errors.New("the files are another space's")
		}
		if err != nil {
			log.Warn("a space of this machine can't be read: it can only be left", "space", id, "err", err)
			others = append(others, domain.Space{ID: id, Unreadable: true})
			continue
		}
		others = append(others, domain.Space{ID: id, Node: st.Keys.ID, Name: st.Section.SpaceName,
			Mode: domain.Settle(st.choices.Get(), c.Defaults, domain.SpaceChoices(st.Section)).Mode})
	}
	return others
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
	if _, _, err := domain.OpenMap(s.Map, s.Trust, s.Keys.Map, s.Keys.ID); err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(from, MapFileName), err)
	}
	return folder.In(cfg.DataDir).Save(s)
}
