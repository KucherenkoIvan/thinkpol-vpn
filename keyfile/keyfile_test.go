package keyfile

import (
	"strings"
	"testing"
)

// The design's table: every field's name and prefix.
func TestFieldsAreTheDesignsTable(t *testing.T) {
	want := map[string]string{ // name: prefix
		"node-id":               "tpnid:",
		"map-private-key":       "tpmapsk:",
		"map-public-key":        "tpmappk:",
		"wireguard-private-key": "tpwgsk:",
		"wireguard-public-key":  "tpwgpk:",
		"space-id":              "tpsid:",
		"ipv6-network":          "",
		"signing-private-key":   "tpsignsk:",
		"signing-public-key":    "tpsignpk:",
		"recovery-private-key":  "tprecsk:",
		"recovery-public-key":   "tprecpk:",
	}
	all := Fields()
	if len(all) != len(want) {
		t.Fatalf("%d fields, want %d", len(all), len(want))
	}
	for _, f := range all {
		if w, ok := want[f.Name]; !ok || f.Prefix != w {
			t.Errorf("%+v, want prefix %q", f, w)
		}
		delete(want, f.Name)
	}
}

// The design's files, each with its fields in order.
func TestFilesAreTheDesignsLayout(t *testing.T) {
	want := map[string][]string{
		"node.key":     {"node-id", "map-private-key", "wireguard-private-key"},
		"<name>.pub":   {"node-id", "map-public-key", "wireguard-public-key"},
		"space.pub":    {"space-id", "signing-public-key", "recovery-public-key"},
		"space.key":    {"space-id", "ipv6-network", "signing-private-key"},
		"recovery.key": {"space-id", "recovery-private-key"},
	}
	all := []File{NodeKey(), NodePublic(), SpacePublic(), SpaceKey(), RecoveryKey()}
	if len(all) != len(want) {
		t.Fatalf("%d files, want %d", len(all), len(want))
	}
	for _, f := range all {
		var got []string
		for _, l := range f.Fields() {
			got = append(got, l.Name)
		}
		if strings.Join(got, " ") != strings.Join(want[f.Name], " ") {
			t.Errorf("%s: %v, want %v", f.Name, got, want[f.Name])
		}
	}
	// The layouts are copies: changing one changes no file.
	NodeKey().Fields()[0] = MapPublicKey()
	Fields()[0] = MapPublicKey()
	if NodeKey().Fields()[0] != NodeID() || Fields()[0] != NodeID() {
		t.Fatal("a returned slice aliases the table")
	}
}

// Each field takes its own prefix and refuses every other one, a field
// without a prefix included, and a field with one refuses an untyped
// value; the refusal names both kinds and never quotes the value.
func TestValueTakesOnlyItsOwnKind(t *testing.T) {
	const hex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	for _, f := range Fields() {
		if got, err := f.Value(f.format(hex)); err != nil || got != hex {
			t.Errorf("%s: %q, %v", f.Name, got, err)
		}
		for _, o := range Fields() {
			if o.Prefix == f.Prefix {
				continue
			}
			_, err := f.Value(o.Prefix + hex)
			switch {
			case err == nil:
				t.Errorf("%s took %q", f.Name, o.Prefix)
			case strings.Contains(err.Error(), hex):
				t.Errorf("%s: the error quotes the value: %v", f.Name, err)
			case o.Prefix != "" && !strings.Contains(err.Error(), "holds "+o.Kind+" ("+o.Prefix+"), not "+f.Kind):
				t.Errorf("%s given %s: %v", f.Name, o.Prefix, err)
			case o.Prefix == "" && !strings.Contains(err.Error(), "must start with "+f.Prefix):
				t.Errorf("%s untyped: %v", f.Name, err)
			}
		}
	}
}
