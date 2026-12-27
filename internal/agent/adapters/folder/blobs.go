package folder

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func blobFileName(sha [32]byte) string { return hex.EncodeToString(sha[:]) }

func isBlobFileName(name string) bool {
	b, err := hex.DecodeString(name)
	return err == nil && len(b) == sha256.Size && name == strings.ToLower(name)
}

// blobIndexFile, beside the blobs, has one line per blob, "<kind> <name>
// <hex sha256> <size>", as named when stored. It is where the previous version
// of a list comes from after a restart.
const blobIndexFile = "index"

const blobIndexLimit = 64 << 10

// Cache is a device's blobs.Store: the lists its rules use must be there
// from the moment it starts, before any peer is reachable. What it reads is
// checked against the map before use, so a file there can't make the node use
// anything the map doesn't name.
type Cache struct {
	Dir string
	Log *slog.Logger
}

func (d Cache) Load(ref netmap.BlobRef) []byte {
	data, err := readBlob(d.Dir, ref)
	if err != nil {
		d.Log.Warn("reading a stored blob", "err", err)
	}
	return data
}

// readBlob returns nil, nil when there is no such file.
func readBlob(dir string, ref netmap.BlobRef) ([]byte, error) {
	bd, err := OpenPrivateDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = bd.Close() }()
	data, _, err := bd.Read(blobFileName(ref.SHA256), int64(min(ref.Size, blobs.MaxBlobSize)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

func (d Cache) Save(ref netmap.BlobRef, data []byte) error {
	bd, err := MakeDir(d.Dir)
	if err != nil {
		return err
	}
	defer func() { _ = bd.Close() }()
	if err := bd.Write(blobFileName(ref.SHA256), data); err != nil {
		return err
	}
	index := slices.DeleteFunc(readBlobIndex(bd), func(r netmap.BlobRef) bool {
		return r.SHA256 == ref.SHA256 || r.Kind == ref.Kind && r.Name == ref.Name && !d.has(bd, r)
	})
	return bd.Write(blobIndexFile, encodeBlobIndex(append(index, ref)))
}

func (d Cache) has(bd *Dir, ref netmap.BlobRef) bool {
	_, _, err := bd.Read(blobFileName(ref.SHA256), int64(min(ref.Size, blobs.MaxBlobSize)))
	return err == nil
}

func (d Cache) Index() []netmap.BlobRef {
	bd, err := OpenPrivateDir(d.Dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			d.Log.Warn("reading the stored blobs' index", "err", err)
		}
		return nil
	}
	defer func() { _ = bd.Close() }()
	return readBlobIndex(bd)
}

// readBlobIndex skips lines it can't read: whatever the index names is checked
// against the map before use anyway.
func readBlobIndex(bd *Dir) []netmap.BlobRef {
	data, _, err := bd.Read(blobIndexFile, blobIndexLimit)
	if err != nil {
		return nil
	}
	var out []netmap.BlobRef
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) != 4 {
			continue
		}
		kind, err1 := strconv.ParseUint(f[0], 10, 8)
		sum, err2 := hex.DecodeString(f[2])
		size, err3 := strconv.ParseUint(f[3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || len(sum) != sha256.Size || netmap.CheckListName(f[1]) != nil || size == 0 {
			continue
		}
		out = append(out, netmap.BlobRef{Kind: netmap.BlobKind(kind), Name: f[1], SHA256: [32]byte(sum), Size: size})
	}
	return out
}

func encodeBlobIndex(refs []netmap.BlobRef) []byte {
	var b strings.Builder
	for _, r := range refs {
		if netmap.CheckListName(r.Name) != nil {
			continue
		}
		fmt.Fprintf(&b, "%d %s %s %d\n", r.Kind, r.Name, blobFileName(r.SHA256), r.Size)
	}
	return []byte(b.String())
}

func (d Cache) Prune(keep []netmap.BlobRef) error {
	bd, err := OpenPrivateDir(d.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = bd.Close() }()
	names, err := bd.Names()
	if err != nil {
		return err
	}
	kept := map[string]bool{}
	for _, ref := range keep {
		kept[blobFileName(ref.SHA256)] = true
	}
	var errs []error
	for _, name := range names {
		ours := isBlobFileName(name) || name == blobIndexFile || strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".new")
		if kept[name] || !ours {
			continue
		}
		if err := bd.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if len(keep) > 0 {
		errs = append(errs, bd.Write(blobIndexFile, encodeBlobIndex(keep)))
	}
	return errors.Join(errs...)
}

// ReadSeeds reads the blobs of header that whoever provisions a server put in
// its seeds directory. A server keeps no blob it fetched on disk
// (docs/design/security.md "Node safety"), so these are never written.
func (f Folder) ReadSeeds(header []netmap.BlobRef, log *slog.Logger) [][]byte {
	var out [][]byte
	var total uint64
	dir := f.Seeds()
	for _, ref := range header {
		if ref.Size > blobs.MaxBlobSize || total+ref.Size > blobs.ServerMaxHeldSize {
			continue
		}
		data, err := readBlob(dir, ref)
		switch {
		case err != nil:
			log.Warn("reading a seeded blob", "err", err)
			continue
		case data == nil:
			continue
		}
		if err := blobs.Check(ref, data); err != nil {
			log.Warn("a seeded blob doesn't match the map; not used", "file", filepath.Join(dir, blobFileName(ref.SHA256)), "err", err)
			continue
		}
		out = append(out, data)
		total += ref.Size
	}
	return out
}
