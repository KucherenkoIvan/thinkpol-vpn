//go:build unix || windows

package trusteddir

import "testing"

type fakeBootKey struct {
	exists, lasting bool
	name            string
}

func (k *fakeBootKey) open() error {
	if !k.exists {
		*k = fakeBootKey{exists: true}
	}
	return nil
}
func (k *fakeBootKey) volatile() (bool, error)  { return !k.lasting, nil }
func (k *fakeBootKey) session() (string, error) { return k.name, nil }
func (k *fakeBootKey) setSession(s string) error {
	k.name = s
	return nil
}
func (k *fakeBootKey) remove() error {
	*k = fakeBootKey{}
	return nil
}

func session(t *testing.T, k bootKey) string {
	t.Helper()
	s, err := sessionOf(k)
	if err != nil || s == "" {
		t.Fatalf("session %q: %v", s, err)
	}
	return s
}

func TestABootKeepsItsSession(t *testing.T) {
	k := &fakeBootKey{}
	first := session(t, k)
	if again := session(t, k); again != first {
		t.Errorf("one boot, two sessions: %q, %q", first, again)
	}
	*k = fakeBootKey{} // a restart
	if next := session(t, k); next == first {
		t.Error("two boots, one session")
	}
}

func TestASessionThatWouldOutliveTheBootIsReplaced(t *testing.T) {
	k := &fakeBootKey{exists: true, lasting: true, name: "old"}
	if s := session(t, k); s == "old" || k.lasting {
		t.Errorf("session %q, lasting key %v", s, k.lasting)
	}
}

func TestAKeyWhoseMakerDiedGetsASession(t *testing.T) {
	session(t, &fakeBootKey{exists: true})
}
