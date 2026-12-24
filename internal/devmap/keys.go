package devmap

import (
	"bytes"
	"cmp"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// The files of a key directory.
const (
	SpaceKeyFile    = "space.key"    // private, stays with the map builder
	RecoveryKeyFile = "recovery.key" // private, kept offline
	TrustFile       = "space.pub"    // every node gets it
)

// Only the node gets its key file; the map builder reads the public one.
func NodeKeyFile(name string) string    { return name + ".key" }
func NodePublicFile(name string) string { return name + ".pub" }

type SpaceKeys struct {
	ID netmap.SpaceID
	// IPv6Network is the space's random ULA /48 (RFC 4193), used unless a
	// spec fixes one.
	IPv6Network netip.Prefix
	Signing     ed25519.PrivateKey
	Recovery    ed25519.PrivateKey
}

func (k SpaceKeys) Trust() netmap.Trust {
	return netmap.Trust{
		SpaceID:     k.ID,
		SigningKey:  k.Signing.Public().(ed25519.PublicKey),
		RecoveryKey: k.Recovery.Public().(ed25519.PublicKey),
	}
}

func (k SpaceKeys) String() string   { return "SpaceKeys(" + k.ID.String() + ", redacted)" }
func (k SpaceKeys) GoString() string { return k.String() }

type NodeKeys struct {
	ID        netmap.NodeID
	Map       netmap.NodePrivateKey
	WireGuard netmap.WireGuardPrivateKey
}

type NodePublic struct {
	ID        netmap.NodeID
	Map       netmap.NodePublicKey
	WireGuard netmap.WireGuardKey
}

func (k NodeKeys) Public() NodePublic {
	return NodePublic{ID: k.ID, Map: k.Map.Public(), WireGuard: k.WireGuard.Public()}
}

// NewSpaceKeys reads crypto/rand when random is nil.
func NewSpaceKeys(random io.Reader) (SpaceKeys, error) {
	random = orCryptoRand(random)
	var k SpaceKeys
	var ula [16]byte
	var signing, recovery [ed25519.SeedSize]byte
	ula[0] = 0xfd
	for _, b := range [][]byte{k.ID[:], ula[1:6], signing[:], recovery[:]} {
		if _, err := io.ReadFull(random, b); err != nil {
			return SpaceKeys{}, err
		}
	}
	k.IPv6Network = netip.PrefixFrom(netip.AddrFrom16(ula), 48)
	k.Signing = ed25519.NewKeyFromSeed(signing[:])
	k.Recovery = ed25519.NewKeyFromSeed(recovery[:])
	return k, nil
}

// NewNodeKeys reads crypto/rand when random is nil.
func NewNodeKeys(random io.Reader) (NodeKeys, error) {
	random = orCryptoRand(random)
	var k NodeKeys
	for k.ID.IsZero() {
		if _, err := io.ReadFull(random, k.ID[:]); err != nil {
			return NodeKeys{}, err
		}
	}
	for _, b := range [][]byte{k.Map[:], k.WireGuard[:]} {
		if _, err := io.ReadFull(random, b); err != nil {
			return NodeKeys{}, err
		}
	}
	k.WireGuard[0] &= 248 // clamped, as `wg genkey` does
	k.WireGuard[31] = k.WireGuard[31]&127 | 64
	return k, nil
}

func orCryptoRand(r io.Reader) io.Reader {
	if r == nil {
		return rand.Reader
	}
	return r
}

// GenerateSpace is all or nothing: no file is replaced, and nothing is left
// behind on failure.
func GenerateSpace(dir, recoveryDir string) (SpaceKeys, error) {
	k, err := NewSpaceKeys(nil)
	if err != nil {
		return SpaceKeys{}, err
	}
	return k, writeKeyFiles(spaceFiles(dir, recoveryDir, k))
}

// GenerateNodes is all or nothing: no file is replaced, and nothing is left
// behind on failure.
func GenerateNodes(dir string, names []string) ([]NodeKeys, error) {
	if len(names) == 0 {
		return nil, errors.New("no node names")
	}
	for i, name := range names {
		if err := CheckName(name); err != nil {
			return nil, err
		}
		if slices.Contains(names[:i], name) {
			return nil, fmt.Errorf("node %s is named twice", name)
		}
	}
	keys := make([]NodeKeys, len(names))
	var files []keyFile
	for i, name := range names {
		k, err := NewNodeKeys(nil)
		if err != nil {
			return nil, err
		}
		keys[i] = k
		files = append(files, nodeFiles(dir, name, k)...)
	}
	return keys, writeKeyFiles(files)
}

// Key files are a few `field: "value"` lines (YAML), laid out as
// internal/keyfile's File says. Values are written quoted, as the node's reader
// expects them; this reader takes them unquoted too.

type keyFile struct {
	path    string
	comment string
	layout  keyfile.File
	values  map[keyfile.Field]string // hex, or the network; the prefix is added when written
}

func spaceFiles(dir, recoveryDir string, k SpaceKeys) []keyFile {
	t := k.Trust()
	id := k.ID.String()
	return []keyFile{
		{filepath.Join(dir, SpaceKeyFile), "Space signing key: private, keep it where maps are built", keyfile.SpaceKey(),
			map[keyfile.Field]string{keyfile.SpaceID(): id, keyfile.IPv6Network(): k.IPv6Network.String(), keyfile.SigningPrivateKey(): hex.EncodeToString(k.Signing.Seed())}},
		{filepath.Join(recoveryDir, RecoveryKeyFile), "Space recovery key: private, keep it offline", keyfile.RecoveryKey(),
			map[keyfile.Field]string{keyfile.SpaceID(): id, keyfile.RecoveryPrivateKey(): hex.EncodeToString(k.Recovery.Seed())}},
		{filepath.Join(dir, TrustFile), "Space public keys: every node verifies its maps with them", keyfile.SpacePublic(),
			map[keyfile.Field]string{keyfile.SpaceID(): id, keyfile.SigningPublicKey(): hex.EncodeToString(t.SigningKey), keyfile.RecoveryPublicKey(): hex.EncodeToString(t.RecoveryKey)}},
	}
}

func nodeFiles(dir, name string, k NodeKeys) []keyFile {
	pub := k.Public()
	id := k.ID.String()
	return []keyFile{
		{filepath.Join(dir, NodeKeyFile(name)), fmt.Sprintf("Keys of node %s: private, only %s gets this file", name, name), keyfile.NodeKey(),
			map[keyfile.Field]string{keyfile.NodeID(): id, keyfile.MapPrivateKey(): hex.EncodeToString(k.Map[:]), keyfile.WireGuardPrivateKey(): hex.EncodeToString(k.WireGuard[:])}},
		{filepath.Join(dir, NodePublicFile(name)), fmt.Sprintf("Id and public keys of node %s, for the map builder", name), keyfile.NodePublic(),
			map[keyfile.Field]string{keyfile.NodeID(): id, keyfile.MapPublicKey(): pub.Map.String(), keyfile.WireGuardPublicKey(): pub.WireGuard.String()}},
	}
}

func writeKeyFiles(files []keyFile) (err error) {
	for _, f := range files {
		if _, err := os.Lstat(f.path); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s exists; keys are never replaced", f.path)
		}
		if len(f.values) != len(f.layout.Fields()) {
			return fmt.Errorf("%s: %d values for %s's %d fields", f.path, len(f.values), f.layout.Name, len(f.layout.Fields()))
		}
	}
	var written []string
	defer func() {
		if err != nil {
			for _, p := range written {
				_ = os.Remove(p)
			}
		}
	}()
	dirs := map[string]bool{}
	for _, f := range files {
		dir := filepath.Dir(f.path)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		dirs[dir] = true
		var b strings.Builder
		b.WriteString("# thinkpol development keys. " + f.comment + ".\n")
		for _, field := range f.layout.Fields() {
			v, ok := f.values[field]
			if !ok {
				return fmt.Errorf("%s: no value for %s", f.path, field.Name)
			}
			fmt.Fprintf(&b, "%s: %q\n", field.Name, field.Format(v))
		}
		if err := writeNew(f.path, []byte(b.String())); err != nil {
			return err
		}
		written = append(written, f.path)
	}
	for dir := range dirs {
		if err := syncDir(dir); err != nil {
			return err
		}
	}
	return nil
}

// writeNew creates path 0600 (a node takes no file others can read) and makes it
// durable.
func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// syncDir makes a directory's new entries durable. Windows can't sync a
// directory, and doesn't need to.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// staged is a file written and synced beside the one that commit replaces with
// it, so a reader never sees half of it. Only the owner can read it.
type staged struct{ tmp, path string }

func stage(path string, data []byte) (staged, error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return staged{}, err
	}
	s := staged{tmp.Name(), path}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		s.discard()
	}
	return s, err
}

func (s staged) commit() error {
	if err := os.Rename(s.tmp, s.path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(s.path))
}

// discard does nothing after commit.
func (s staged) discard() { _ = os.Remove(s.tmp) }

type keyFields map[string]scalar

// checkPrivate refuses a file others can read. The mode can't be checked on
// Windows.
func checkPrivate(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s: mode %04o lets others read a private key; chmod 600 it", path, perm)
	}
	return nil
}

// readKeyFile checks fields in the file's order, so the first wrong one is
// reported.
func readKeyFile(path string, private bool, layout keyfile.File) (keyFields, error) {
	if private {
		if err := checkPrivate(path); err != nil {
			return nil, err
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f keyFields
	if err := yaml.UnmarshalWithOptions(data, &f); err != nil {
		return nil, decodeError(path, err)
	}
	want := layout.Fields()
	at := keyPositions(data)
	for name, v := range f {
		if _, ok := at[name]; !ok {
			at[name] = v.pos
		}
	}
	names := slices.Collect(maps.Keys(f))
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(at[a].Line, at[b].Line), cmp.Compare(at[a].Col, at[b].Col))
	})
	for _, name := range names {
		if slices.ContainsFunc(want, func(w keyfile.Field) bool { return w.Name == name }) {
			continue
		}
		return nil, &Error{File: path, Pos: at[name], Msg: fmt.Sprintf("unknown field %q", name)}
	}
	for _, w := range want {
		if !f[w.Name].set() {
			return nil, &Error{File: path, Msg: w.Name + " is missing"}
		}
	}
	return f, nil
}

// keyPositions: a field whose value is null has no position of its own (its
// scalar is never decoded), so file order comes from the keys.
func keyPositions(data []byte) map[string]Pos {
	at := map[string]Pos{}
	file, err := parser.ParseBytes(data, 0)
	if err != nil {
		return at
	}
	for _, doc := range file.Docs {
		var values []*ast.MappingValueNode
		switch body := doc.Body.(type) {
		case *ast.MappingNode:
			values = body.Values
		case *ast.MappingValueNode:
			values = []*ast.MappingValueNode{body}
		}
		for _, v := range values {
			if t := v.Key.GetToken(); t != nil {
				if _, seen := at[t.Value]; !seen {
					at[t.Value] = posOf(v.Key)
				}
			}
		}
	}
	return at
}

func parseField[T any](path string, f keyFields, field keyfile.Field, parse func(string) (T, error)) (T, error) {
	v := f[field.Name]
	s, err := field.Value(v.text)
	if err != nil {
		var zero T
		return zero, &Error{File: path, Pos: v.pos, Msg: fmt.Sprintf("%s: %v", field.Name, err)}
	}
	t, err := parse(s)
	if err != nil {
		return t, &Error{File: path, Pos: v.pos, Msg: fmt.Sprintf("%s: %s", field.Name, strings.TrimPrefix(err.Error(), "netmap: "))}
	}
	return t, nil
}

func parseSeed(s string) (ed25519.PrivateKey, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != ed25519.SeedSize {
		return nil, fmt.Errorf("must be %d hex bytes", ed25519.SeedSize)
	}
	return ed25519.NewKeyFromSeed(b), nil
}

func parseEd25519Public(s string) (ed25519.PublicKey, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("must be %d hex bytes", ed25519.PublicKeySize)
	}
	return b, nil
}

func parseULA(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil || !netmap.IsOverlayIPv6(p) {
		return netip.Prefix{}, errors.New("must be a ULA /48") // s may be a key pasted into the wrong line
	}
	return p, nil
}

// ReadSpaceKeys leaves out the recovery key, which building maps doesn't need.
func ReadSpaceKeys(path string) (SpaceKeys, error) {
	f, err := readKeyFile(path, true, keyfile.SpaceKey())
	if err != nil {
		return SpaceKeys{}, err
	}
	var k SpaceKeys
	if k.ID, err = parseField(path, f, keyfile.SpaceID(), netmap.ParseSpaceID); err != nil {
		return SpaceKeys{}, err
	}
	if k.IPv6Network, err = parseField(path, f, keyfile.IPv6Network(), parseULA); err != nil {
		return SpaceKeys{}, err
	}
	if k.Signing, err = parseField(path, f, keyfile.SigningPrivateKey(), parseSeed); err != nil {
		return SpaceKeys{}, err
	}
	return k, nil
}

type RecoveryKeys struct {
	ID       netmap.SpaceID
	Recovery ed25519.PrivateKey
}

func (k RecoveryKeys) String() string   { return "RecoveryKeys(" + k.ID.String() + ", redacted)" }
func (k RecoveryKeys) GoString() string { return k.String() }

func ReadRecoveryKey(path string) (RecoveryKeys, error) {
	f, err := readKeyFile(path, true, keyfile.RecoveryKey())
	if err != nil {
		return RecoveryKeys{}, err
	}
	var k RecoveryKeys
	if k.ID, err = parseField(path, f, keyfile.SpaceID(), netmap.ParseSpaceID); err != nil {
		return RecoveryKeys{}, err
	}
	if k.Recovery, err = parseField(path, f, keyfile.RecoveryPrivateKey(), parseSeed); err != nil {
		return RecoveryKeys{}, err
	}
	return k, nil
}

func ReadTrust(path string) (netmap.Trust, error) {
	f, err := readKeyFile(path, false, keyfile.SpacePublic())
	if err != nil {
		return netmap.Trust{}, err
	}
	var t netmap.Trust
	if t.SpaceID, err = parseField(path, f, keyfile.SpaceID(), netmap.ParseSpaceID); err != nil {
		return netmap.Trust{}, err
	}
	if t.SigningKey, err = parseField(path, f, keyfile.SigningPublicKey(), parseEd25519Public); err != nil {
		return netmap.Trust{}, err
	}
	if t.RecoveryKey, err = parseField(path, f, keyfile.RecoveryPublicKey(), parseEd25519Public); err != nil {
		return netmap.Trust{}, err
	}
	return t, nil
}

func ReadNodeKey(path string) (NodeKeys, error) {
	f, err := readKeyFile(path, true, keyfile.NodeKey())
	if err != nil {
		return NodeKeys{}, err
	}
	var k NodeKeys
	if k.ID, err = parseNodeID(path, f); err != nil {
		return NodeKeys{}, err
	}
	if k.Map, err = parseField(path, f, keyfile.MapPrivateKey(), netmap.ParseNodePrivateKey); err != nil {
		return NodeKeys{}, err
	}
	if k.WireGuard, err = parseField(path, f, keyfile.WireGuardPrivateKey(), netmap.ParseWireGuardPrivateKey); err != nil {
		return NodeKeys{}, err
	}
	return k, nil
}

func parseNodeID(path string, f keyFields) (netmap.NodeID, error) {
	id, err := parseField(path, f, keyfile.NodeID(), netmap.ParseNodeID)
	if err == nil && id.IsZero() {
		err = &Error{File: path, Pos: f[keyfile.NodeID().Name].pos, Msg: "node-id is zero"}
	}
	return id, err
}

func ReadNodePublic(path string) (NodePublic, error) {
	f, err := readKeyFile(path, false, keyfile.NodePublic())
	if err != nil {
		return NodePublic{}, err
	}
	var p NodePublic
	if p.ID, err = parseNodeID(path, f); err != nil {
		return NodePublic{}, err
	}
	if p.Map, err = parseField(path, f, keyfile.MapPublicKey(), netmap.ParseNodePublicKey); err != nil {
		return NodePublic{}, err
	}
	if p.WireGuard, err = parseField(path, f, keyfile.WireGuardPublicKey(), netmap.ParseWireGuardKey); err != nil {
		return NodePublic{}, err
	}
	return p, nil
}

// Keys are what Plan needs besides the spec, Nodes by name.
type Keys struct {
	Space       netmap.SpaceID
	IPv6Network netip.Prefix
	Signing     ed25519.PrivateKey
	RecoveryKey ed25519.PublicKey
	Nodes       map[string]NodePublic
}

func (k Keys) Trust() netmap.Trust {
	return netmap.Trust{SpaceID: k.Space, SigningKey: k.Signing.Public().(ed25519.PublicKey), RecoveryKey: k.RecoveryKey}
}

func (k Keys) String() string   { return "Keys(" + k.Space.String() + ", redacted)" }
func (k Keys) GoString() string { return k.String() }

func LoadKeys(dir string, s *Spec) (Keys, error) {
	sk, err := ReadSpaceKeys(filepath.Join(dir, SpaceKeyFile))
	if err != nil {
		return Keys{}, err
	}
	trust, err := ReadTrust(filepath.Join(dir, TrustFile))
	if err != nil {
		return Keys{}, err
	}
	if trust.SpaceID != sk.ID || !bytes.Equal(trust.SigningKey, sk.Signing.Public().(ed25519.PublicKey)) {
		return Keys{}, fmt.Errorf("%s and %s are not of the same space", filepath.Join(dir, SpaceKeyFile), filepath.Join(dir, TrustFile))
	}
	k := Keys{Space: sk.ID, IPv6Network: sk.IPv6Network, Signing: sk.Signing, RecoveryKey: trust.RecoveryKey, Nodes: map[string]NodePublic{}}
	var errs []error
	for _, n := range s.Nodes {
		path := filepath.Join(dir, NodePublicFile(n.Name))
		pub, err := ReadNodePublic(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			errs = append(errs, &Error{File: s.File, Pos: n.Pos, Msg: fmt.Sprintf("%s: no keys in %s (make them with `thinkpol dev keygen node -out %s %s`)", n.Name, path, dir, n.Name), Err: err})
		case err != nil:
			errs = append(errs, &Error{File: s.File, Pos: n.Pos, Msg: fmt.Sprintf("%s: %v", n.Name, err), Err: err})
		default:
			k.Nodes[n.Name] = pub
		}
	}
	return k, errors.Join(errs...)
}

type Names map[netmap.NodeID]string

// ReadNames skips files that aren't node public files.
func ReadNames(dir string) (Names, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.pub"))
	if err != nil {
		return nil, err
	}
	names := Names{}
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".pub")
		if CheckName(name) != nil {
			continue
		}
		if pub, err := ReadNodePublic(p); err == nil {
			names[pub.ID] = name
		}
	}
	return names, nil
}

func (n Names) Of(id netmap.NodeID) string {
	if name, ok := n[id]; ok {
		return id.String() + " (" + name + ")"
	}
	return id.String()
}
