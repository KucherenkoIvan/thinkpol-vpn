package devmap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// SecretsFile is in the key directory: private, stays with the map builder.
const SecretsFile = "link-secrets.json"

// secretLife is how old secrets get before the next map replaces them, and how
// long the replaced ones still work: so there are never more than two of a link.
const secretLife = 30 * 24 * time.Hour

// Secrets are what the maps of one space share: a secret per link and transport,
// and a key per reality listener. All are replaced together, so that a dialer's
// previous secret always goes with its server's previous key.
type Secrets struct {
	random io.Reader
	space  netmap.SpaceID
	made   time.Time
	kept   map[string]secret
	// used are those of the map being built, all the next file holds.
	used map[string]secret
	// last is nil if the file has none; next is the map's being built.
	last, next *mapShape
}

type secret struct {
	Secret   []byte `json:"secret"`
	Previous []byte `json:"previous,omitempty"` // works until secretLife after made
}

type secretsJSON struct {
	Comment string            `json:"comment"`
	Space   string            `json:"space-id"`
	Made    time.Time         `json:"made"`
	Secrets map[string]secret `json:"secrets"`
	LastMap *mapShape         `json:"last-map,omitempty"`
}

// NewSecrets reads crypto/rand when random is nil.
func NewSecrets(space netmap.SpaceID, now time.Time, random io.Reader) *Secrets {
	return &Secrets{random: orCryptoRand(random), space: space, made: now.Truncate(time.Second), used: map[string]secret{}}
}

func (s *Secrets) String() string   { return "Secrets(" + s.space.String() + ", redacted)" }
func (s *Secrets) GoString() string { return s.String() }

func (s *Secrets) previousUntil() time.Time { return s.made.Add(secretLife) }

// readSecrets' errors never quote the file.
func readSecrets(path string, space netmap.SpaceID) (*Secrets, error) {
	if err := checkPrivate(path); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f secretsJSON
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&f) != nil || f.Made.IsZero() || !f.LastMap.wellFormed() {
		return nil, fmt.Errorf("%s: not a file of link secrets; restore it, or remove it to give every link a new secret, which cuts off every node until it has the next map", path)
	}
	if f.Space != space.String() {
		return nil, fmt.Errorf("%s: holds the link secrets of another space, not %v", path, space)
	}
	s := NewSecrets(space, f.Made, nil)
	s.kept, s.last = f.Secrets, f.LastMap
	return s, nil
}

func (s *Secrets) stage(path string) (staged, error) {
	data, err := json.MarshalIndent(secretsJSON{
		Comment: "thinkpol development keys. Link secrets of the last map built: private, keep it where maps are built.",
		Space:   s.space.String(), Made: s.made.UTC(), Secrets: s.used, LastMap: s.next,
	}, "", "  ")
	if err != nil {
		return staged{}, err
	}
	return stage(path, append(data, '\n'))
}

func (s *Secrets) replace(now time.Time) {
	for name, v := range s.kept {
		s.kept[name] = secret{Previous: v.Secret}
	}
	s.made = now.Truncate(time.Second)
}

func (s *Secrets) previousRuns(now time.Time) bool {
	if !now.Before(s.previousUntil()) {
		return false
	}
	for _, v := range s.kept {
		if v.Previous != nil {
			return true
		}
	}
	return false
}

// get goes by the nodes' ids: a reissued node has a new one, so nothing of the
// old one is accepted.
func (s *Secrets) get(from, to netmap.NodeID, what string, size int) (secret, error) {
	name := from.String() + " " + to.String() + " " + what
	v := s.kept[name]
	if v.Secret == nil {
		v.Secret = make([]byte, size)
		if _, err := io.ReadFull(s.random, v.Secret); err != nil {
			return secret{}, err
		}
	}
	if len(v.Secret) != size || v.Previous != nil && len(v.Previous) != size {
		return secret{}, fmt.Errorf("%s: a secret of %s has the wrong length", SecretsFile, name)
	}
	s.used[name] = v
	return v, nil
}

type BuildOptions struct {
	KeysDir string
	Out     string
	Version uint64 // 0 is past the map in Out
	Now     time.Time
	// Rotate replaces every secret whatever its age. Out must hold a map.
	Rotate bool
	// Force rotates even while secrets from an earlier change still work, and
	// so cuts off the nodes that have only those.
	Force bool
	// AllowCutOff builds a map that cuts nodes off from the network.
	AllowCutOff bool
}

type Built struct {
	Version uint64
	Size    int
	// PreviousUntil is set if this map replaced the secrets: the ones before
	// work until then.
	PreviousUntil time.Time
	// NothingKept: Out held a map, but no secrets of it were kept, so nodes
	// that have it can't connect to nodes that have the new one.
	NothingKept bool
	// Removed are the last map's nodes that aren't in the spec any more, CutOff
	// those that need this map by hand (AllowCutOff).
	Removed, CutOff []string
}

// BuildFile builds the space's next map and writes it with its secrets. The
// secrets go first: if the map isn't written after them, the next build still
// knows what the nodes have, which the other order would lose.
func BuildFile(s *Spec, k Keys, o BuildOptions) (Built, error) {
	deployed, err := os.ReadFile(o.Out)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Built{}, err
	}
	_, verr := netmap.Verify(deployed, k.Trust())
	if o.Rotate {
		if err != nil {
			return Built{}, fmt.Errorf("%s: %w; a rotation replaces a deployed map, the first build is dev map build", o.Out, err)
		}
		if verr != nil {
			return Built{}, fmt.Errorf("%s is not a valid map of space %v: %w", o.Out, k.Space, verr)
		}
	}
	b := Built{Version: o.Version}
	if b.Version == 0 {
		b.Version = NextVersion(o.Now, deployed, k.Trust())
	}

	path := filepath.Join(o.KeysDir, SecretsFile)
	secrets, err := readSecrets(path, k.Space)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		secrets = NewSecrets(k.Space, o.Now, nil)
		b.NothingKept = verr == nil
	case err != nil:
		return Built{}, err
	case o.Rotate && !o.Force && secrets.previousRuns(o.Now):
		return Built{}, fmt.Errorf("the secrets replaced on %s still work until %s, for nodes without a newer map: rotate after that, or with -force, which cuts those nodes off; to only make the map again, use dev map build",
			Date(secrets.made), Date(secrets.previousUntil()))
	case o.Rotate || !o.Now.Before(secrets.made.Add(secretLife)):
		secrets.replace(o.Now)
		b.PreviousUntil = secrets.previousUntil()
	}

	env, err := Build(s, k, b.Version, secrets)
	if err != nil {
		return Built{}, err
	}
	b.Size = len(env)
	if secrets.last != nil {
		if err := b.compare(s, k, secrets.last, secrets.next, o.AllowCutOff); err != nil {
			return Built{}, err
		}
	}
	newSecrets, err := secrets.stage(path)
	if err != nil {
		return Built{}, err
	}
	defer newSecrets.discard()
	newMap, err := stage(o.Out, env)
	if err != nil {
		return Built{}, err
	}
	defer newMap.discard()
	if err := newSecrets.commit(); err != nil {
		return Built{}, err
	}
	return b, newMap.commit()
}

func (b *Built) compare(s *Spec, k Keys, last, next *mapShape, allowCutOff bool) error {
	var order []string
	for _, n := range s.Nodes {
		order = append(order, k.Nodes[n.Name].ID.String())
	}
	cut := last.cutOff(next, order)
	if len(cut) > 0 && !allowCutOff {
		return cutOffError(cut)
	}
	for _, c := range cut {
		b.CutOff = append(b.CutOff, c.name)
	}
	for id, n := range last.Nodes {
		if _, ok := next.Nodes[id]; !ok && !next.hasName(n.Name) {
			b.Removed = append(b.Removed, n.Name)
		}
	}
	slices.Sort(b.Removed)
	return nil
}

// Date is how the builder shows when secrets end.
func Date(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }
