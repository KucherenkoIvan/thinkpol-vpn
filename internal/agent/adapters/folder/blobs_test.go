package folder

import (
	"bytes"
	"crypto/sha256"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func newList(t *testing.T, name, prefix string) ([]byte, netmap.BlobRef) {
	t.Helper()
	var b lists.Builder
	if err := b.AddPrefix(netip.MustParsePrefix(prefix)); err != nil {
		t.Fatal(err)
	}
	set, _ := b.Build()
	data := set.Blob()
	return data, netmap.BlobRef{Kind: netmap.BlobGeoIP, Name: name, SHA256: sha256.Sum256(data), Size: uint64(len(data))}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	d, err := OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	got, err := d.Names()
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	return got
}

func TestCache(t *testing.T) {
	ru, ruRef := newList(t, "ru", "192.0.2.0/24")
	de, deRef := newList(t, "de", "198.51.100.0/24")
	bd := filepath.Join(trusteddirtest.TempDir(t), "blobs")
	d := Cache{Dir: bd, Log: slog.New(slog.DiscardHandler)}

	if got := d.Load(ruRef); got != nil {
		t.Fatalf("an empty store loaded %d bytes", len(got))
	}
	if err := d.Prune(nil); err != nil {
		t.Fatalf("pruning nothing: %v", err)
	}
	for _, b := range []struct {
		ref  netmap.BlobRef
		data []byte
	}{{ruRef, ru}, {deRef, de}} {
		if err := d.Save(b.ref, b.data); err != nil {
			t.Fatal(err)
		}
		if got := d.Load(b.ref); !bytes.Equal(got, b.data) {
			t.Fatalf("loaded %x", got)
		}
	}

	// Prune keeps what it is told and leaves what isn't a blob alone.
	writeFile(t, filepath.Join(bd, "README"), []byte("x"), 0o600)
	writeFile(t, filepath.Join(bd, "."+blobFileName(deRef.SHA256)+".new"), []byte("x"), 0o600)
	if err := d.Prune([]netmap.BlobRef{ruRef}); err != nil {
		t.Fatal(err)
	}
	if got := names(t, bd); !slices.Equal(got, []string{blobFileName(ruRef.SHA256), "README", blobIndexFile}) {
		t.Errorf("after pruning: %v", got)
	}
	// A torn index line costs that line only.
	writeFile(t, filepath.Join(bd, blobIndexFile), append([]byte("junk\n1 bad name 00 1\n"), encodeBlobIndex([]netmap.BlobRef{ruRef})...), 0o600)
	if got := d.Index(); len(got) != 1 || got[0] != ruRef {
		t.Fatalf("index %+v", got)
	}
	_ = os.Remove(filepath.Join(bd, "README"))
	if err := d.Prune(nil); err != nil {
		t.Fatal(err)
	}
	if got := names(t, bd); len(got) != 0 {
		t.Errorf("after pruning all: %v", got)
	}
}

func TestReadSeeds(t *testing.T) {
	ru, ruRef := newList(t, "ru", "192.0.2.0/24")
	de, deRef := newList(t, "de", "198.51.100.0/24")
	_, unseeded := newList(t, "by", "203.0.113.0/24")
	header := []netmap.BlobRef{ruRef, deRef, unseeded}
	f := newFolder(t)
	bd := f.Seeds()
	if got := f.ReadSeeds(header, slog.New(slog.DiscardHandler)); got != nil {
		t.Fatalf("seeds without their directory: %d", len(got))
	}
	writeFile(t, filepath.Join(bd, blobFileName(ruRef.SHA256)), ru, 0o600)
	tampered := bytes.Clone(de)
	tampered[len(tampered)-1] ^= 1
	writeFile(t, filepath.Join(bd, blobFileName(deRef.SHA256)), tampered, 0o600)
	var logs bytes.Buffer
	got := f.ReadSeeds(header, slog.New(slog.NewTextHandler(&logs, nil)))
	if len(got) != 1 || !bytes.Equal(got[0], ru) {
		t.Fatalf("seeds %d; want ru alone", len(got))
	}
	if !bytes.Contains(logs.Bytes(), []byte("a seeded blob doesn't match the map")) {
		t.Errorf("no warning about the tampered seed:\n%s", &logs)
	}
}
