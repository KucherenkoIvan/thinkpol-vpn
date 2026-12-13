package keyfile

import (
	"strings"
	"testing"
)

// The design's table: every field's name, old name and prefix.
func TestFieldsAreTheDesignsTable(t *testing.T) {
	want := map[string][2]string{ // name: old name, prefix
		"node-id":               {"", "tpnid:"},
		"map-private-key":       {"map-key", "tpmapsk:"},
		"map-public-key":        {"map-key", "tpmappk:"},
		"wireguard-private-key": {"wireguard-key", "tpwgsk:"},
		"wireguard-public-key":  {"wireguard-key", "tpwgpk:"},
		"space-id":              {"", "tpsid:"},
		"ipv6-network":          {"", ""},
		"signing-private-key":   {"signing-key", "tpsignsk:"},
		"signing-public-key":    {"signing-key", "tpsignpk:"},
		"recovery-private-key":  {"recovery-key", "tprecsk:"},
		"recovery-public-key":   {"recovery-key", "tprecpk:"},
	}
	if len(Fields) != len(want) {
		t.Fatalf("%d fields, want %d", len(Fields), len(want))
	}
	for _, f := range Fields {
		if w, ok := want[f.Name]; !ok || f.Was != w[0] || f.Prefix != w[1] {
			t.Errorf("%+v, want was %q prefix %q", f, w[0], w[1])
		}
		delete(want, f.Name)
	}
}

// Each field takes its own prefix and refuses every other one, and an
// untyped value; the refusal names both kinds and never quotes the value.
func TestValueTakesOnlyItsOwnKind(t *testing.T) {
	const hex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	for _, f := range Fields {
		if got, err := f.Value(f.Format(hex)); err != nil || got != hex {
			t.Errorf("%s: %q, %v", f.Name, got, err)
		}
		if f.Prefix == "" {
			continue
		}
		for _, o := range Fields {
			if o.Prefix == f.Prefix {
				continue
			}
			_, err := f.Value(o.Prefix + hex)
			switch {
			case err == nil:
				t.Errorf("%s took %q", f.Name, o.Prefix)
			case strings.Contains(err.Error(), hex):
				t.Errorf("%s: the error quotes the value: %v", f.Name, err)
			case o.Prefix != "" && !strings.Contains(err.Error(), o.Kind):
				t.Errorf("%s given %s: %v", f.Name, o.Prefix, err)
			case o.Prefix == "" && !strings.Contains(err.Error(), "must start with "+f.Prefix):
				t.Errorf("%s untyped: %v", f.Name, err)
			}
		}
	}
}

func TestRenamedNamesTheNewField(t *testing.T) {
	got := Renamed("map-key", NodeID, MapPrivateKey, WireGuardPrivateKey)
	if !strings.HasPrefix(got, "map-key is the old name of map-private-key:") {
		t.Errorf("map-key: %q", got)
	}
	// The fix: every line of the file with its typed value.
	for _, line := range []string{`node-id: "tpnid:<hex>"`, `map-private-key: "tpmapsk:<hex>"`, `wireguard-private-key: "tpwgsk:<hex>"`} {
		if !strings.Contains(got, line) {
			t.Errorf("no %s in %q", line, got)
		}
	}
	if got := Renamed("signing-key", SpaceID, IPv6Network, SigningPrivateKey); !strings.Contains(got, `ipv6-network: "<network>"`) || !strings.Contains(got, `signing-private-key: "tpsignsk:<hex>"`) {
		t.Errorf("signing-key in space.key: %q", got)
	}
	if got := Renamed("map-key", NodeID, MapPublicKey); !strings.HasPrefix(got, "map-key is the old name of map-public-key:") {
		t.Errorf("map-key in a .pub: %q", got)
	}
	for _, name := range []string{"node-id", "extra", ""} {
		if got := Renamed(name, NodeID, MapPrivateKey, WireGuardPrivateKey); got != "" {
			t.Errorf("%q: %q", name, got)
		}
	}
}
