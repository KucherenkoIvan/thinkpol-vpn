package keyfile

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func TestKeyFilesParse(t *testing.T) {
	k := NodeKeys{ID: netmap.NodeID{1, 2, 3}, Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	got, err := ParseNodeKeys("node.key", k.Text())
	if err != nil || got != k {
		t.Fatalf("got %v, %v", got, err)
	}
	// Unquoted values read the same.
	plain := strings.ReplaceAll(string(k.Text()), `"`, "")
	if got, err := ParseNodeKeys("node.key", []byte(plain)); err != nil || got != k {
		t.Fatalf("unquoted: %v, %v", got, err)
	}
	mapHex := hex.EncodeToString(k.Map[:])
	for _, tc := range []struct{ name, file, want string }{
		{"unknown field", string(k.Text()) + "extra: \"" + mapHex + "\"\n", `node.key:5: unknown field "extra"`},
		{"twice", string(k.Text()) + "node-id: \"tpnid:01\"\n", "node.key:5: node-id given twice"},
		{"missing", strings.Replace(string(k.Text()), "map-private-key", "# map-private-key", 1), "map-private-key is missing"},
		{"not a field", string(k.Text()) + "junk\n", "node.key:5: not a `field: value` line"},
		{"bad key", strings.Replace(string(k.Text()), mapHex, mapHex[2:], 1), "map-private-key: must be 32 hex bytes"},
		{"zero id", strings.Replace(string(k.Text()), k.ID.String(), netmap.NodeID{}.String(), 1), "node-id is zero"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseNodeKeys("node.key", []byte(tc.file))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), mapHex) {
				t.Fatalf("the error quotes the private key: %v", err)
			}
		})
	}
}

// The reader takes node.key and space.pub only with their
// fields' typed values: a value of any other kind, or an untyped one, is
// refused naming the field, and never quoted.
func TestKeyFilesRefuseAValueOfAnotherKind(t *testing.T) {
	k := NodeKeys{ID: netmap.NodeID{1, 2, 3}, Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	tr := netmap.Trust{SpaceID: netmap.NewSpaceID(), SigningKey: make([]byte, 32), RecoveryKey: make([]byte, 32)}
	prefixes := []string{""} // untyped
	for _, f := range Fields() {
		if f.Prefix != "" {
			prefixes = append(prefixes, f.Prefix)
		}
	}
	for _, file := range []struct {
		layout File
		text   string
		parse  func([]byte) error
	}{
		{NodeKey(), string(k.Text()), func(b []byte) error { _, err := ParseNodeKeys("node.key", b); return err }},
		{SpacePublic(), string(TrustText(tr)), func(b []byte) error { _, err := ParseTrust("space.pub", b); return err }},
	} {
		if err := file.parse([]byte(file.text)); err != nil {
			t.Fatalf("%s as written: %v", file.layout.Name, err)
		}
		for _, field := range file.layout.Fields() {
			typed := field.Name + `: "` + field.Prefix
			if !strings.Contains(file.text, typed) {
				t.Fatalf("%s has no %s", file.layout.Name, typed)
			}
			for _, other := range prefixes {
				if other == field.Prefix {
					continue
				}
				t.Run(file.layout.Name+"/"+field.Name+"/"+other, func(t *testing.T) {
					err := file.parse([]byte(strings.Replace(file.text, typed, field.Name+`: "`+other, 1)))
					if err == nil || !strings.Contains(err.Error(), field.Name+": ") {
						t.Fatalf("got %v, want a refusal naming %s", err, field.Name)
					}
					for _, secret := range []string{hex.EncodeToString(k.Map[:]), hex.EncodeToString(k.WireGuard[:])} {
						if strings.Contains(err.Error(), secret) {
							t.Fatalf("the error quotes a private key: %v", err)
						}
					}
				})
			}
		}
	}
}
