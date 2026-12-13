package netmap

import (
	"errors"
	"testing"

	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/encoding/protowire"
)

// fieldNumbers walks a serialized message and calls visit with each
// field's number and, for a length-delimited field, its bytes.
func fieldNumbers(t *testing.T, b []byte, visit func(num protowire.Number, value []byte)) {
	t.Helper()
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			t.Fatalf("bad tag: %v", protowire.ParseError(n))
		}
		b = b[n:]
		var value []byte
		if typ == protowire.BytesType {
			value, n = protowire.ConsumeBytes(b)
		} else {
			n = protowire.ConsumeFieldValue(num, typ, b)
		}
		if n < 0 {
			t.Fatalf("field %d: %v", num, protowire.ParseError(n))
		}
		b = b[n:]
		visit(num, value)
	}
}

// openRaw opens the section sealed to key and returns its serialized
// Section, padding removed.
func openRaw(t *testing.T, m *Map, key NodePrivateKey) []byte {
	t.Helper()
	pub := key.Public()
	for _, s := range m.sections {
		if p, ok := box.OpenAnonymous(nil, s, (*[32]byte)(&pub), (*[32]byte)(&key)); ok {
			content, err := unpad(p)
			if err != nil {
				t.Fatal(err)
			}
			return content
		}
	}
	t.Fatal("no section for the key")
	return nil
}

// TestBuiltSectionsWriteOnlyNewFields: the builder writes the r6 fields
// and none of the numbers the revision reserved, on servers and devices
// alike.
func TestBuiltSectionsWriteOnlyNewFields(t *testing.T) {
	f := newFixture(t, 3, 2) // 0, 1 entries (relay), 2 exit, 3 and 4 devices
	f.contents.Recipients[3].Section.Node.Name = "laptop"
	f.contents.Recipients[3].Section.SpaceName = "home"
	m := f.verify(t, f.build(t))

	reservedNode := map[protowire.Number]bool{2: true, 3: true, 4: true, 5: true, 6: true, 7: true, 8: true, 9: true, 10: true}
	for i, key := range f.keys {
		want := f.contents.Recipients[i].Section
		var nodeFields, serverFields, sectionFields []protowire.Number
		fieldNumbers(t, openRaw(t, m, key), func(num protowire.Number, value []byte) {
			sectionFields = append(sectionFields, num)
			switch num {
			case 14:
				t.Errorf("recipient %d: section writes reserved field 14 (space name)", i)
			case 5:
				fieldNumbers(t, value, func(num protowire.Number, value []byte) {
					nodeFields = append(nodeFields, num)
					if reservedNode[num] {
						t.Errorf("recipient %d: node writes reserved field %d", i, num)
					}
					if num == 13 {
						fieldNumbers(t, value, func(num protowire.Number, _ []byte) { serverFields = append(serverFields, num) })
					}
				})
			case 8:
				fieldNumbers(t, value, func(num protowire.Number, _ []byte) {
					if num == 2 {
						t.Errorf("recipient %d: inbound link writes reserved field 2 (peer kind)", i)
					}
				})
			}
		})
		has := func(fields []protowire.Number, num protowire.Number) bool {
			for _, f := range fields {
				if f == num {
					return true
				}
			}
			return false
		}
		if !has(nodeFields, 11) || !has(nodeFields, 12) {
			t.Errorf("recipient %d: node fields %v lack the addresses (11, 12)", i, nodeFields)
		}
		if server := want.Node.Kind == NodeServer; has(nodeFields, 13) != server {
			t.Errorf("recipient %d, a %v: server settings written %v", i, want.Node.Kind, has(nodeFields, 13))
		}
		for num, on := range map[protowire.Number]bool{1: want.Node.AllowIngress, 2: want.Node.AllowRelay, 3: want.Node.AllowEgress, 4: len(want.Node.Listeners) > 0} {
			if has(serverFields, num) != on {
				t.Errorf("recipient %d: server field %d written %v, want %v", i, num, has(serverFields, num), on)
			}
		}
		if named := want.Node.Name != ""; has(sectionFields, 15) != named {
			t.Errorf("recipient %d: dns written %v, want %v", i, has(sectionFields, 15), named)
		}
	}

	got, err := m.Open(f.keys[3])
	if err != nil || got.Node.Name != "laptop" || got.SpaceName != "home" {
		t.Errorf("names read back as %q, %q (err %v)", got.Node.Name, got.SpaceName, err)
	}
}

// TestOlderReaderRefusesSections: every built section needs reader 2, so
// a reader-1 node refuses the map rather than misread it as a node with no
// addresses or roles.
func TestOlderReaderRefusesSections(t *testing.T) {
	if SectionReader != 2 {
		t.Fatalf("SectionReader = %d, want 2", SectionReader)
	}
	f := newFixture(t, 2, 2)
	m := f.verify(t, f.build(t))
	for i, key := range f.keys {
		if _, err := m.open(key, 1); !errors.Is(err, ErrUnsupportedFormat) {
			t.Errorf("recipient %d: a reader-1 node opens its section: err = %v", i, err)
		}
		s, err := m.Open(key)
		if err != nil || s.MinReader != 2 {
			t.Errorf("recipient %d: reader %d, err %v; want reader 2", i, s.MinReader, err)
		}
	}
}
