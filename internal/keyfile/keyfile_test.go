package keyfile

import (
	"errors"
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
	all := Fields()
	if len(all) != len(want) {
		t.Fatalf("%d fields, want %d", len(all), len(want))
	}
	for _, f := range all {
		if w, ok := want[f.Name]; !ok || f.Was != w[0] || f.Prefix != w[1] {
			t.Errorf("%+v, want was %q prefix %q", f, w[0], w[1])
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
	all := Files()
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
	Files()[0] = SpaceKey()
	if NodeKey().Fields()[0] != NodeID() || Fields()[0] != NodeID() || Files()[0].Name != "node.key" {
		t.Fatal("a returned slice aliases the table")
	}
}

// Each field takes its own prefix and refuses every other one, a field
// without a prefix included, and a field with one refuses an untyped
// value; the refusal names both kinds and never quotes the value.
func TestValueTakesOnlyItsOwnKind(t *testing.T) {
	const hex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	for _, f := range Fields() {
		if got, err := f.Value(f.Format(hex)); err != nil || got != hex {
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

func TestOldNameNamesTheNewField(t *testing.T) {
	err := NodeKey().OldName("map-key")
	if !errors.Is(err, ErrOldName) || !strings.HasPrefix(err.Error(), "map-key is the old name of map-private-key:") {
		t.Fatalf("map-key: %v", err)
	}
	// The fix: every line of the file with its typed value, and where the
	// commands are.
	for _, line := range []string{`node-id: "tpnid:<hex>"`, `map-private-key: "tpmapsk:<hex>"`, `wireguard-private-key: "tpwgsk:<hex>"`, "docs/runbook-pre-controller.md"} {
		if !strings.Contains(err.Error(), line) {
			t.Errorf("no %s in %q", line, err)
		}
	}
	if err := SpaceKey().OldName("signing-key"); err == nil || !strings.Contains(err.Error(), `ipv6-network: "<network>"`) || !strings.Contains(err.Error(), `signing-private-key: "tpsignsk:<hex>"`) {
		t.Errorf("signing-key in space.key: %v", err)
	}
	if err := NodePublic().OldName("map-key"); err == nil || !strings.HasPrefix(err.Error(), "map-key is the old name of map-public-key:") {
		t.Errorf("map-key in a .pub: %v", err)
	}
	for _, name := range []string{"node-id", "extra", "", "signing-key"} {
		if err := NodeKey().OldName(name); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
}
