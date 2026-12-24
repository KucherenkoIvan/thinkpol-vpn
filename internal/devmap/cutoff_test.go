package devmap

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Two servers that aren't peers: device a carries maps between them. phone has
// one server; exit is reached through relays.
const cutSpec = `nodes:
  - {name: s1, kind: server, endpoints: ["udp://192.0.2.1:4500"], ingress: true, relay: true}
  - {name: s2, kind: server, endpoints: ["udp://192.0.2.2:4500"], ingress: true, relay: true}
  - {name: exit, kind: server, endpoints: ["udp://192.0.2.3:4500"], egress: true}
  - {name: a, kind: device}
  - {name: b, kind: device}
  - {name: phone, kind: device}
  - {name: c, kind: device}
paths:
  - [a, s1]
  - [a, s2]
  - [b, s1]
  - [phone, s2]
  - [a, s1, exit]
`

const realityOnlySpec = `nodes:
  - name: s
    kind: server
    endpoints: [reality://192.0.2.1:443]
    reality: {target: 192.0.2.80:443, server_names: [www.example.net]}
    ingress: true
  - {name: a, kind: device}
  - {name: b, kind: device}
paths:
  - [a, s]
  - [b, s]
`

// refused are the names in the error's list, in order; nil if err is nil.
func refused(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		return nil
	}
	var names []string
	for _, m := range regexp.MustCompile(`(?m)^  (\S+) `).FindAllStringSubmatch(err.Error(), -1) {
		names = append(names, m[1])
	}
	if names == nil {
		t.Fatalf("refused for another reason: %v", err)
	}
	return names
}

func TestAMapThatCutsNodesOff(t *testing.T) {
	const s1, s2, exit = "192.0.2.1:4500", "192.0.2.2:4500", "192.0.2.3:4500"
	for _, tt := range []struct {
		name    string
		spec    string
		replace []string // old, new, …
		cut     []string
		mention string // the machine or thing the reason has to name
	}{
		{name: "nothing changes", spec: cutSpec},
		{"a device's only server moves", cutSpec, []string{s2, "192.0.2.9:4500"}, []string{"s2", "phone"}, "s2 is its only server"},
		{"a server gets one more address", cutSpec, []string{`"udp://` + s2 + `"`, `"udp://192.0.2.9:4500", "udp://` + s2 + `"`}, nil, ""},
		{"a server beside others moves", cutSpec, []string{s1, "192.0.2.9:4500"}, []string{"s1", "exit", "b"}, "s1 is its only server"},
		{"a relayed server moves", cutSpec, []string{exit, "192.0.2.9:4500"}, []string{"exit"}, "exit's address"},
		{"the space falls into two", cutSpec, []string{"  - [a, s2]\n", ""}, []string{"s2", "phone"}, "between a and s2"},
		{"the only server leaves", cutSpec, []string{"  - {name: s2, kind: server, endpoints: [\"udp://" + s2 + "\"], ingress: true, relay: true}\n", "", "  - [a, s2]\n", "", "[phone, s2]", "[phone, s1]"}, []string{"phone"}, "s2 leaves"},
		{"a device leaves", cutSpec, []string{"  - {name: b, kind: device}\n", "", "  - [b, s1]\n", ""}, nil, ""},
		{"the device between two servers leaves", cutSpec, []string{"  - {name: a, kind: device}\n", "", "  - [a, s1]\n", "", "  - [a, s2]\n", "", "  - [a, s1, exit]\n", ""}, []string{"s2", "exit", "phone"}, "a leaves"},
		{"a device is added first", cutSpec, []string{"nodes:\n", "nodes:\n  - {name: new, kind: device}\n", "paths:\n", "paths:\n  - [new, s1]\n"}, nil, ""},
		{"a device's address in the space changes", cutSpec, []string{"{name: phone,", "{name: phone, ipv4: 100.64.0.77,"}, []string{"phone"}, "ipv4: 100.64.0.6"},
		{"two linked servers swap places", cutSpec + "  - [s1, s2]\n", []string{"{name: s1,", "{name: s2,", s1, s2, "{name: s2,", "{name: s1,", s2, s1}, nil, ""},
		{"reality: another name", realityOnlySpec, []string{"[www.example.net]", "[www.example.com]"}, []string{"a", "b"}, "s is its only server"},
		{"reality: one more name", realityOnlySpec, []string{"[www.example.net]", "[www.example.net, www.example.com]"}, nil, ""},
		{"reality: a new name first, unknown to the old map", realityOnlySpec, []string{"[www.example.net]", "[www.example.com, www.example.net]"}, []string{"a", "b"}, "server name"},
		{"reality: the old name goes at once", strings.Replace(realityOnlySpec, "[www.example.net]", "[www.example.net, www.example.com]", 1), []string{"[www.example.net, www.example.com]", "[www.example.com]"}, []string{"a", "b"}, "server name"},
		{"a device that no map reached before", cutSpec + "  - [c, s1, b]\n", []string{"[a, s1]", "[a, s1]"}, nil, ""},
		{"reality beside udp: another name", strings.Replace(realityOnlySpec, "[reality:", "[udp://192.0.2.1:4500, reality:", 1), []string{"[www.example.net]", "[www.example.com]"}, nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBuilder(t)
			b.spec(tt.spec)
			if _, err := b.at(day0, false, false); err != nil {
				t.Fatal(err)
			}
			mapBefore, file := readFile(t, b.opts.Out), b.file()
			b.spec(strings.NewReplacer(tt.replace...).Replace(tt.spec))
			_, err := b.at(day0.Add(day), false, false)
			if got := refused(t, err); !slices.Equal(got, tt.cut) {
				t.Fatalf("cut off %v, want %v: %v", got, tt.cut, err)
			}
			if err == nil {
				return
			}
			if !strings.Contains(err.Error(), tt.mention) {
				t.Errorf("no word of %q: %v", tt.mention, err)
			}
			if !bytes.Equal(mapBefore, readFile(t, b.opts.Out)) || !bytes.Equal(file, b.file()) {
				t.Error("the refused build changed a file")
			}

			// Only its own flag forces it, and the next map is compared with
			// the forced one.
			if _, err := b.at(day0.Add(day), true, true); err == nil {
				t.Error("a forced rotation cut nodes off")
			}
			b.opts.AllowCutOff = true
			built, err := b.at(day0.Add(day), false, false)
			if err != nil || !slices.Equal(built.CutOff, tt.cut) {
				t.Fatalf("forced: cut off %v, %v", built.CutOff, err)
			}
			b.opts.AllowCutOff = false
			if _, err := b.at(day0.Add(2*day), false, false); err != nil {
				t.Errorf("the same spec after the forced map: %v", err)
			}
		})
	}
}

// Of two servers, the first in the spec dials.
func TestServersThatSwapPlacesAreCutOff(t *testing.T) {
	x := `  - {name: x, kind: server, endpoints: ["udp://192.0.2.1:4500"]}` + "\n"
	y := `  - {name: y, kind: server, endpoints: ["udp://192.0.2.2:4500"], ingress: true}` + "\n"
	rest := "  - {name: d, kind: device}\npaths:\n  - [x, y]\n  - [d, y]\n"
	b := newBuilder(t)
	b.spec("nodes:\n" + x + y + rest)
	if _, err := b.at(day0, false, false); err != nil {
		t.Fatal(err)
	}
	b.spec("nodes:\n" + y + x + rest)
	if _, err := b.at(day0.Add(day), false, false); !slices.Equal(refused(t, err), []string{"x"}) {
		t.Errorf("want x cut off: %v", err)
	}
}

func TestAServerMovesInTwoMaps(t *testing.T) {
	b := newBuilder(t)
	const old, moved = `"udp://192.0.2.2:4500"`, `"udp://192.0.2.9:4500"`
	for _, endpoints := range []string{old, moved + ", " + old, moved} {
		b.spec(strings.Replace(cutSpec, old, endpoints, 1))
		if _, err := b.at(day0, false, false); err != nil {
			t.Fatalf("%s: %v", endpoints, err)
		}
	}
}

// Nodes keep their addresses in the space when one before them leaves, and
// neither that one nor a node with new keys counts as cut off.
func TestRemovedAndReissuedNodesStopNothing(t *testing.T) {
	b := newBuilder(t)
	b.build(day0)
	b.spec(strings.NewReplacer("  - {name: a, kind: device}\n", "", "  - [a, s]\n", "").Replace(pairSpec))
	built, err := b.at(day0.Add(day), false, false)
	if err != nil || !slices.Equal(built.Removed, []string{"a"}) {
		t.Fatalf("removed %v, %v", built.Removed, err)
	}
	b.spec(pairSpec)
	b.reissue("a")
	if built, err := b.at(day0.Add(2*day), false, false); err != nil || len(built.Removed) != 0 {
		t.Errorf("a is back: removed %v, %v", built.Removed, err)
	}
	b.reissue("a")
	if built, err := b.at(day0.Add(3*day), false, false); err != nil || len(built.Removed) != 0 {
		t.Errorf("new keys for a: removed %v, %v", built.Removed, err)
	}
	b.reissue("s")
	if _, err := b.at(day0.Add(4*day), false, false); !slices.Equal(refused(t, err), []string{"a", "b"}) {
		t.Errorf("new keys for the only server: %v", err)
	}
}

func TestASecretsFileWithoutTheLastMapStopsNothing(t *testing.T) {
	b := newBuilder(t)
	b.build(day0)
	path := filepath.Join(b.opts.KeysDir, SecretsFile)
	data := regexp.MustCompile(`(?s),\s*"last-map": .*\}`).ReplaceAll(b.file(), []byte("}"))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	b.spec(strings.ReplaceAll(pairSpec, "192.0.2.1:", "192.0.2.9:"))
	if _, err := b.at(day0.Add(day), false, false); err != nil {
		t.Error(err)
	}

	bad := regexp.MustCompile(`(?s)"paths": \[.*\]`).ReplaceAll(b.file(), []byte(`"paths": [[]]`))
	if err := os.WriteFile(path, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.at(day0.Add(day), false, false); err == nil {
		t.Error("read a file with an empty path")
	}
}
