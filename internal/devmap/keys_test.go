package devmap

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

func TestKeyFilesRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	offline := filepath.Join(t.TempDir(), "offline")
	space, err := GenerateSpace(dir, offline)
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := GenerateNodes(dir, []string{"device-a", "server-1"})
	if err != nil {
		t.Fatal(err)
	}

	sk, err := ReadSpaceKeys(filepath.Join(dir, SpaceKeyFile))
	if err != nil || sk.ID != space.ID || sk.IPv6Network != space.IPv6Network || !sk.Signing.Equal(space.Signing) {
		t.Fatalf("space key %v, %v", sk, err)
	}
	trust, err := ReadTrust(filepath.Join(dir, TrustFile))
	want := space.Trust()
	if err != nil || trust.SpaceID != want.SpaceID || !bytes.Equal(trust.SigningKey, want.SigningKey) || !bytes.Equal(trust.RecoveryKey, want.RecoveryKey) {
		t.Fatalf("trust %+v, %v", trust, err)
	}
	for i, name := range []string{"device-a", "server-1"} {
		k, err := ReadNodeKey(filepath.Join(dir, name+".key"))
		if err != nil || k != nodes[i] {
			t.Fatalf("%s key: %v", name, err)
		}
		pub, err := ReadNodePublic(filepath.Join(dir, name+".pub"))
		if err != nil || pub != nodes[i].Public() {
			t.Fatalf("%s public: %v", name, err)
		}
	}
	names, err := ReadNames(dir)
	if err != nil || len(names) != 2 || names[nodes[0].ID] != "device-a" || names[nodes[1].ID] != "server-1" {
		t.Fatalf("names %v, %v", names, err)
	}

	rk, err := ReadRecoveryKey(filepath.Join(offline, RecoveryKeyFile))
	if err != nil || rk.ID != space.ID || !rk.Recovery.Equal(space.Recovery) || strings.Contains(fmt.Sprint(rk), hex.EncodeToString(space.Recovery.Seed())) {
		t.Fatalf("recovery key %v, %v", rk, err)
	}

	// The recovery key went where it was told, and only there.
	if _, err := os.Stat(filepath.Join(dir, RecoveryKeyFile)); !os.IsNotExist(err) {
		t.Fatal("recovery.key written next to the signing key")
	}
	rec := readFile(t, filepath.Join(offline, RecoveryKeyFile))
	if !bytes.Contains(rec, []byte(hex.EncodeToString(space.Recovery.Seed()))) || !strings.HasPrefix(string(rec), "# thinkpol development keys.") {
		t.Fatalf("recovery.key:\n%s", rec)
	}
}

// Every space is random: its id, its /48 and its keys; every node id too.
func TestGeneratedValuesAreRandom(t *testing.T) {
	a, _ := NewSpaceKeys(nil)
	b, _ := NewSpaceKeys(nil)
	if a.ID == b.ID || a.IPv6Network == b.IPv6Network || a.Signing.Equal(b.Signing) {
		t.Fatal("two spaces share values")
	}
	if !netmap.IsOverlayIPv6(a.IPv6Network) {
		t.Fatalf("IPv6 network %v", a.IPv6Network)
	}
	m, _ := NewNodeKeys(nil)
	n, _ := NewNodeKeys(nil)
	if m.ID == n.ID || m.ID.IsZero() || m.Map == n.Map || m.WireGuard == n.WireGuard {
		t.Fatal("two nodes share values")
	}
	if m.WireGuard[0]&7 != 0 || m.WireGuard[31]&0x80 != 0 || m.WireGuard[31]&0x40 == 0 {
		t.Fatal("WireGuard private key not clamped")
	}
}

// Files get exactly 0600 or 0644 whatever the umask.
func TestKeyFileModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	for _, umask := range []int{0o077, 0o000, 0o022} {
		t.Run(fmt.Sprintf("umask %04o", umask), func(t *testing.T) {
			restore := setUmask(umask)
			defer restore()
			dir := t.TempDir()
			if _, err := GenerateSpace(dir, dir); err != nil {
				t.Fatal(err)
			}
			if _, err := GenerateNodes(dir, []string{"server-1"}); err != nil {
				t.Fatal(err)
			}
			if err := WriteMap(filepath.Join(dir, "map.bin"), []byte("x")); err != nil {
				t.Fatal(err)
			}
			for file, want := range map[string]os.FileMode{
				SpaceKeyFile: 0o600, RecoveryKeyFile: 0o600, TrustFile: 0o644, "server-1.key": 0o600, "server-1.pub": 0o644, "map.bin": 0o644,
			} {
				fi, err := os.Stat(filepath.Join(dir, file))
				if err != nil {
					t.Fatal(err)
				}
				if fi.Mode().Perm() != want {
					t.Errorf("%s: mode %v, want %v", file, fi.Mode().Perm(), want)
				}
			}
		})
	}
}

func TestPrivateKeyFilesOthersCanReadAreRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	dir := t.TempDir()
	if _, err := GenerateSpace(dir, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateNodes(dir, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o644} {
		for _, file := range []string{"a.key", SpaceKeyFile} {
			path := filepath.Join(dir, file)
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			var err error
			if file == SpaceKeyFile {
				_, err = ReadSpaceKeys(path)
			} else {
				_, err = ReadNodeKey(path)
			}
			if err == nil || !strings.Contains(err.Error(), "lets others read a private key") {
				t.Errorf("%s at %v: %v", file, mode, err)
			}
			if err := os.Chmod(path, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := ReadNodeKey(filepath.Join(dir, "a.key")); err != nil {
		t.Fatal(err)
	}
}

// A keygen run writes all its files or none, and never replaces one.
func TestKeygenIsAllOrNothing(t *testing.T) {
	dir := t.TempDir()
	if _, err := GenerateNodes(dir, []string{"b"}); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, filepath.Join(dir, "b.key"))
	for _, names := range [][]string{
		{"a", "b", "c"},   // b exists
		{"a", "c", "a"},   // a twice
		{"a", "../c"},     // a path
		{"a", "recovery"}, // a space file
		{"a", "C"},        // not a name
	} {
		if _, err := GenerateNodes(dir, names); err == nil {
			t.Errorf("%v accepted", names)
		}
		if _, err := os.Stat(filepath.Join(dir, "a.key")); !os.IsNotExist(err) {
			t.Fatalf("%v: a.key written", names)
		}
	}
	if !bytes.Equal(readFile(t, filepath.Join(dir, "b.key")), before) {
		t.Fatal("b.key replaced")
	}

	// A space whose recovery key exists is refused before anything is
	// written; one that can't write its last file leaves nothing behind.
	if err := os.WriteFile(filepath.Join(dir, RecoveryKeyFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateSpace(dir, dir); err == nil || !strings.Contains(err.Error(), "never replaced") {
		t.Fatalf("over a recovery key: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, SpaceKeyFile)); !os.IsNotExist(err) {
		t.Fatal("space.key written next to another space's recovery key")
	}
	notADir := filepath.Join(dir, "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "keys")
	if _, err := GenerateSpace(other, notADir); err == nil {
		t.Fatal("recovery key written into a file")
	}
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Fatalf("left behind: %v", entries)
	}
}

func TestKeysPrintRedacted(t *testing.T) {
	space, _ := NewSpaceKeys(nil)
	keys := Keys{Space: space.ID, Signing: space.Signing}
	node, _ := NewNodeKeys(nil)
	secrets := []string{hex.EncodeToString(space.Signing.Seed()), hex.EncodeToString(space.Recovery.Seed()), hex.EncodeToString(node.Map[:]), hex.EncodeToString(node.WireGuard[:])}
	seed := space.Signing.Seed()
	asDecimals := fmt.Sprintf("%d %d %d %d", seed[0], seed[1], seed[2], seed[3]) // how %v prints bytes
	for _, v := range []any{space, keys, node, &space, &keys} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
			out := fmt.Sprintf(format, v)
			for _, s := range secrets {
				if strings.Contains(out, s) || strings.Contains(out, asDecimals) {
					t.Errorf("%s of %T prints a private key: %s", format, v, out)
				}
			}
		}
	}
}

func TestLoadKeysChecksTheSpaceFilesMatch(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	if _, err := GenerateSpace(dir, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateSpace(other, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(other, TrustFile), filepath.Join(dir, TrustFile)); err != nil {
		t.Fatal(err)
	}
	f := labFixture(t)
	if _, err := LoadKeys(dir, f.spec); err == nil || !strings.Contains(err.Error(), "are not of the same space") {
		t.Fatalf("err %v", err)
	}
}

func TestKeyFileErrorsNameTheirLocation(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	id := `node-id: "tpnid:0102030405060708"` + "\n"
	key := strings.Repeat("11", 32)
	sk := func(hex string) string { return "map-private-key: tpmapsk:" + hex + "\n" }
	wg := "wireguard-private-key: tpwgsk:" + key + "\n"
	for _, tt := range []struct {
		file, content, want string
		pub                 bool
	}{
		{"a.key", id + sk("00") + wg, "a.key:2:18: map-private-key: node private key must be 32 hex bytes", false},
		{"b.key", id + sk(key) + wg + "extra: 1\n", `b.key:4:1: unknown field "extra"`, false},
		{"c.key", id + sk(key), "c.key: wireguard-private-key is missing", false},
		{"d.key", `node-id: "tpnid:0000000000000000"` + "\n" + sk(key) + wg, "d.key:1:10: node-id is zero", false},
		{"e.pub", id + "map-public-key: tpmappk:" + strings.Repeat("00", 32) + "\nwireguard-public-key: tpwgpk:" + key + "\n", "e.pub:2:17: map-public-key: node public key", true}, // low-order
		{"f.key", id + "map-private-key: [1]\n" + wg, "f.key:2:18: expected a single value", false},
	} {
		path := write(tt.file, tt.content)
		var err error
		if tt.pub {
			_, err = ReadNodePublic(path)
		} else {
			_, err = ReadNodeKey(path)
		}
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v\nwant %q", tt.file, err, tt.want)
		}
	}

	// Unquoted values read as written.
	k, err := ReadNodeKey(write("g.key", "node-id: tpnid:1234567812345678\nmap-private-key: tpmapsk:"+key+"\n"+wg))
	if err != nil || hex.EncodeToString(k.Map[:]) != key || k.ID.String() != "1234567812345678" {
		t.Errorf("unquoted values: %v", err)
	}

	// A field given twice is refused, whichever value comes last.
	if _, err := ReadNodeKey(write("h.key", id+sk(key)+wg+sk(key))); err == nil || !strings.Contains(err.Error(), "h.key:4:1:") || !strings.Contains(err.Error(), `"map-private-key" already defined`) {
		t.Errorf("a field twice: %v", err)
	}

	// The first wrong field in the file is the one reported, whatever the
	// map's order.
	for range 20 {
		_, err := ReadNodeKey(write("i.key", "zeta: 1\nalpha: 1\nbeta: 1\n"+id+sk(key)+wg))
		if err == nil || !strings.Contains(err.Error(), `i.key:1:1: unknown field "zeta"`) {
			t.Fatalf("first unknown field: %v", err)
		}
	}
	// A field without a value is in file order too, at its key.
	for range 20 {
		_, err := ReadNodeKey(write("j.key", "zeta: 1\nwireguard-key:\n"+id+sk(key)+wg))
		if err == nil || !strings.Contains(err.Error(), `j.key:1:1: unknown field "zeta"`) {
			t.Fatalf("a null field before the first wrong one: %v", err)
		}
		_, err = ReadNodeKey(write("k.key", id+"map-key:\nzeta: 1\n"+sk(key)+wg))
		if err == nil || !strings.Contains(err.Error(), "k.key:2:1: map-key is the old name of map-private-key") {
			t.Fatalf("a null old field: %v", err)
		}
	}
}

// keyFileCase is one file keygen writes, its layout, and its reader.
type keyFileCase struct {
	file   string
	layout keyfile.File
	read   func(string) error
}

func generatedKeyFiles(t *testing.T) (dir string, cases []keyFileCase) {
	t.Helper()
	dir = t.TempDir()
	if _, err := GenerateSpace(dir, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateNodes(dir, []string{"n"}); err != nil {
		t.Fatal(err)
	}
	return dir, []keyFileCase{
		{"n.key", keyfile.NodeKey(), func(p string) error { _, err := ReadNodeKey(p); return err }},
		{"n.pub", keyfile.NodePublic(), func(p string) error { _, err := ReadNodePublic(p); return err }},
		{SpaceKeyFile, keyfile.SpaceKey(), func(p string) error { _, err := ReadSpaceKeys(p); return err }},
		{TrustFile, keyfile.SpacePublic(), func(p string) error { _, err := ReadTrust(p); return err }},
		{RecoveryKeyFile, keyfile.RecoveryKey(), func(p string) error { _, err := ReadRecoveryKey(p); return err }},
	}
}

// Every file keygen writes holds exactly its fields, in order, each value
// typed with its field's prefix.
func TestKeygenWritesTypedValues(t *testing.T) {
	dir, cases := generatedKeyFiles(t)
	for _, c := range cases {
		lines := strings.Split(strings.TrimSuffix(string(readFile(t, filepath.Join(dir, c.file))), "\n"), "\n")
		fields := c.layout.Fields()
		if len(lines) != len(fields)+1 || !strings.HasPrefix(lines[0], "# ") {
			t.Fatalf("%s:\n%s", c.file, strings.Join(lines, "\n"))
		}
		for i, f := range fields {
			if want := f.Name + `: "` + f.Prefix; !strings.HasPrefix(lines[i+1], want) || len(lines[i+1]) <= len(want)+1 {
				t.Errorf("%s line %d: %q, want %s<value>", c.file, i+2, lines[i+1], want)
			}
		}
	}
}

// A value typed as any other field's, or not typed at all, is refused,
// naming the field: for every field of every file, the IPv6 network
// included. The value put there is another line's of the key directory,
// private keys included, and no error quotes any value of the directory.
func TestKeyFilesRefuseAValueOfAnotherKind(t *testing.T) {
	dir, cases := generatedKeyFiles(t)
	values := map[string]string{} // prefix: the directory's value of that kind
	var secrets []string
	for _, c := range cases {
		for _, m := range regexp.MustCompile(`(?m)^[a-z0-9-]+: "(tp[a-z]+:)?([^"]+)"$`).FindAllStringSubmatch(string(readFile(t, filepath.Join(dir, c.file))), -1) {
			values[m[1]] = m[2]
			secrets = append(secrets, m[2])
		}
	}
	if len(values) != len(keyfile.Fields()) {
		t.Fatalf("values of %d kinds, want %d", len(values), len(keyfile.Fields()))
	}
	type kind struct{ prefix, value string }
	var kinds []kind
	for prefix, v := range values {
		kinds = append(kinds, kind{prefix, v})
	}
	kinds = append(kinds, kind{"", values[keyfile.SigningPrivateKey().Prefix]}) // bare hex, as before typed values
	for _, c := range cases {
		good := string(readFile(t, filepath.Join(dir, c.file)))
		for _, f := range c.layout.Fields() {
			line := regexp.MustCompile(`(?m)^` + f.Name + `: ".*"$`)
			for i, k := range kinds {
				prefix, v := k.prefix, k.value
				if prefix == f.Prefix && (prefix != "" || i < len(kinds)-1) {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/%d%s", c.file, f.Name, i, prefix), func(t *testing.T) {
					path := filepath.Join(t.TempDir(), c.file)
					text := line.ReplaceAllLiteralString(good, f.Name+`: "`+prefix+v+`"`)
					if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
					err := c.read(path)
					if err == nil || !strings.Contains(err.Error(), f.Name+": ") {
						t.Fatalf("got %v, want a refusal naming %s", err, f.Name)
					}
					for _, s := range secrets {
						if strings.Contains(err.Error(), s) {
							t.Fatalf("the error quotes a value: %v", err)
						}
					}
				})
			}
		}
		if err := c.read(filepath.Join(dir, c.file)); err != nil {
			t.Fatalf("%s as written: %v", c.file, err)
		}
	}
}

// A key file as keygen wrote it before typed values, old names and bare
// hex, is refused naming its old field and the new one.
func TestKeyFilesRefuseTheOldFormat(t *testing.T) {
	dir, cases := generatedKeyFiles(t)
	for _, c := range cases {
		old := string(readFile(t, filepath.Join(dir, c.file)))
		var renamed []keyfile.Field
		for _, f := range c.layout.Fields() {
			name := f.Name
			if f.Was != "" {
				name = f.Was
				renamed = append(renamed, f)
			}
			old = strings.Replace(old, f.Name+`: "`+f.Prefix, name+`: "`, 1)
		}
		if len(renamed) == 0 {
			t.Fatalf("%s has no renamed field", c.file)
		}
		path := filepath.Join(t.TempDir(), c.file)
		if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		// The first renamed field in the file is the one reported.
		err := c.read(path)
		if err == nil || !errors.Is(err, keyfile.ErrOldName) || !strings.Contains(err.Error(), renamed[0].Was+" is the old name of "+renamed[0].Name) {
			t.Errorf("%s: %v", c.file, err)
		}
		// inspect names nodes from the .pub files: an old one is refused
		// there too, not skipped unnamed.
		if c.layout.Name == keyfile.NodePublic().Name {
			if _, err := ReadNames(filepath.Dir(path)); !errors.Is(err, keyfile.ErrOldName) {
				t.Errorf("ReadNames over an old %s: %v", c.file, err)
			}
		}
	}
}
