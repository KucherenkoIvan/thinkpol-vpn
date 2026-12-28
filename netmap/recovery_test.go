package netmap

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	netmapv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/netmap/v1"
)

// recovered is the space's map once the recovery key named another signing key.
func (f *fixture) recovered(t *testing.T, epoch, version uint64, signing ed25519.PrivateKey) []byte {
	t.Helper()
	record, err := SignRecovery(f.recovery, Recovery{SpaceID: f.contents.SpaceID, KeyEpoch: epoch, SigningKey: signing.Public().(ed25519.PublicKey)})
	if err != nil {
		t.Fatal(err)
	}
	c := f.contents
	c.Version, c.Recovery = version, record
	env, err := Build(signing, c)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func (f *fixture) at(t *testing.T, version uint64) []byte {
	t.Helper()
	c := f.contents
	c.Version = version
	env, err := Build(f.signing, c)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestANodeFollowsTheRecoveryKey(t *testing.T) {
	f := newFixture(t, 1, 1)
	second, third := newKeyPair(t), newKeyPair(t)
	first := f.verify(t, f.at(t, 9))

	stolen := f.at(t, MaxVersion)
	now, err := first.Next(f.recovered(t, 5, 1, second))
	if err != nil {
		t.Fatalf("a lower version in a higher epoch: %v", err)
	}
	if _, err := now.Open(f.keys[0]); err != nil {
		t.Errorf("its section: %v", err)
	}
	if h := now.Header(); h.KeyEpoch != 5 || h.Order() <= f.verify(t, stolen).Header().Order() {
		t.Errorf("epoch %d, and in order after the stolen key's highest map: %v", h.KeyEpoch, h.Order())
	}
	for name, env := range map[string][]byte{
		"the old key's highest version":        stolen,
		"the same map":                         now.Bytes(),
		"another key in the same epoch":        f.recovered(t, 5, 2, third),
		"a higher version of an earlier epoch": f.recovered(t, 4, MaxVersion, third),
		"the old key named by an older record": f.recovered(t, 4, MaxVersion, f.signing),
		"the same key in an earlier epoch":     f.recovered(t, 4, MaxVersion, second),
	} {
		if _, err := now.Next(env); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	for name, env := range map[string][]byte{
		"the next version": f.recovered(t, 5, 2, second), "the next recovery": f.recovered(t, 6, 1, third),
	} {
		if _, err := now.Next(env); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	// One that was off, and a server's worker, know the first key only.
	if _, err := Verify(f.recovered(t, 6, 3, third), f.trust()); err != nil {
		t.Errorf("a node that knows the first signing key: %v", err)
	}
	// One that joins by a link knows no recovery key.
	link := Trust{SpaceID: f.contents.SpaceID, SigningKey: second.Public().(ed25519.PublicKey)}
	if _, err := Verify(now.Bytes(), link); err != nil {
		t.Errorf("a machine with a link of the new key: %v", err)
	}
	link.SigningKey = f.signingPublic()
	if _, err := Verify(now.Bytes(), link); !errors.Is(err, ErrBadSignature) {
		t.Errorf("a machine with a link of the old key: %v", err)
	}
}

// TestOnlyTheRecoveryKeyChangesTheSigningKey is what somebody with the old signing
// key, or a key of theirs, may send.
func TestOnlyTheRecoveryKeyChangesTheSigningKey(t *testing.T) {
	f := newFixture(t, 1, 1)
	theirs := newKeyPair(t)
	theirPublic := theirs.Public().(ed25519.PublicKey)
	record := func(key ed25519.PrivateKey, r Recovery) []byte {
		t.Helper()
		b, err := SignRecovery(key, r)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	right := Recovery{SpaceID: f.contents.SpaceID, KeyEpoch: 5, SigningKey: theirPublic}
	// env signs a map of an epoch with any key and puts any record after it.
	env := func(key ed25519.PrivateKey, epoch uint64, recovery []byte) []byte {
		body := decodeBody(t, f.at(t, 9))
		body.Header.KeyEpoch, body.Header.SigningPublicKey = epoch, key.Public().(ed25519.PublicKey)
		b := signEnvelope(t, key, marshal(t, body))
		if recovery != nil {
			b = protowire.AppendBytes(protowire.AppendTag(b, 3, protowire.BytesType), recovery)
		}
		return b
	}
	withContext := func(context string) []byte {
		content := marshal(t, &netmapv1.RecoveryRecord{SpaceId: right.SpaceID[:], KeyEpoch: 5, SigningPublicKey: theirPublic})
		b, err := sign(f.recovery, context, content)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	good := record(f.recovery, right)
	otherSpace, otherEpoch, oldKey := right, right, right
	otherSpace.SpaceID, otherEpoch.KeyEpoch, oldKey.SigningKey = NewSpaceID(), 6, f.signingPublic()

	if _, err := Verify(env(theirs, 5, good), f.trust()); err != nil {
		t.Fatalf("the right record: %v", err)
	}
	for name, b := range map[string][]byte{
		"no record":                           env(theirs, 5, nil),
		"an epoch without a record":           env(f.signing, 5, nil),
		"a record in epoch 0":                 env(theirs, 0, good),
		"signed by the old signing key":       env(theirs, 5, record(f.signing, right)),
		"signed by the new key itself":        env(theirs, 5, record(theirs, right)),
		"of another space":                    env(theirs, 5, record(f.recovery, otherSpace)),
		"of another epoch":                    env(theirs, 5, record(f.recovery, otherEpoch)),
		"for another key than the map's":      env(theirs, 5, record(f.recovery, oldKey)),
		"signed as a map is":                  env(theirs, 5, withContext(signatureContext)),
		"with a byte after it":                env(theirs, 5, append(bytes.Clone(good), 0)),
		"twice":                               protowire.AppendBytes(protowire.AppendTag(env(theirs, 5, good), 3, protowire.BytesType), good),
		"cut short":                           env(theirs, 5, good[:len(good)-1]),
		"empty":                               env(theirs, 5, []byte{}),
		"the old key's map behind the record": env(f.signing, 5, good),
	} {
		if _, err := Verify(b, f.trust()); err == nil {
			t.Errorf("%s: taken", name)
		}
		if _, err := Verify(b, Trust{SpaceID: f.contents.SpaceID, SigningKey: f.signingPublic()}); err == nil {
			t.Errorf("%s: taken by a machine that knows no recovery key", name)
		}
	}
	if b, err := SignRecovery(f.recovery, Recovery{SpaceID: right.SpaceID, SigningKey: theirPublic}); err == nil {
		t.Errorf("a record for epoch 0: %x", b)
	}
	c := f.contents
	c.Recovery = good
	if _, err := Build(f.signing, c); !errors.Is(err, ErrInvalidContents) {
		t.Errorf("a map built with a key its record doesn't name: %v", err)
	}
}
