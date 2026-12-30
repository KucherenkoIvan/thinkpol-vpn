package netmap

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	netmapv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/netmap/v1"
)

const recoveryContext = "thinkpol-vpn recovery v1"

// Recovery is the one statement that a recovery key signs: from this key epoch on, the space's
// signing key is this one. Epoch 0 is the space's first signing key and has no record.
type Recovery struct {
	SpaceID    SpaceID
	KeyEpoch   uint64
	SigningKey ed25519.PublicKey
}

// SignRecovery returns the signed record for [Contents].Recovery. Nodes take the epoch only if it
// is higher than the one they are in.
func SignRecovery(recoveryKey ed25519.PrivateKey, r Recovery) ([]byte, error) {
	if len(recoveryKey) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%w: recovery key of %d bytes", ErrInvalidContents, len(recoveryKey))
	}
	if err := r.wellFormed(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidContents, err)
	}
	record, err := proto.MarshalOptions{Deterministic: true}.Marshal(&netmapv1.RecoveryRecord{
		SpaceId: r.SpaceID[:], KeyEpoch: r.KeyEpoch, SigningPublicKey: r.SigningKey,
	})
	if err != nil {
		return nil, fmt.Errorf("netmap: encoding the recovery record: %w", err)
	}
	return sign(recoveryKey, recoveryContext, record)
}

// OpenRecovery checks a record that [SignRecovery] made and returns what it says. Its errors are
// [ErrMalformed] and [ErrBadSignature].
func OpenRecovery(signed []byte, recoveryKey ed25519.PublicKey) (Recovery, error) {
	if len(recoveryKey) != ed25519.PublicKeySize {
		return Recovery{}, fmt.Errorf("netmap: recovery key of %d bytes", len(recoveryKey))
	}
	record, sig, rest, err := parseSigned(signed)
	if err != nil {
		return Recovery{}, err
	}
	if len(rest) > 0 {
		return Recovery{}, fmt.Errorf("%w: trailing bytes after the recovery record", ErrMalformed)
	}
	if ed25519.VerifyWithOptions(recoveryKey, record, sig, &ed25519.Options{Context: recoveryContext}) != nil {
		return Recovery{}, fmt.Errorf("%w of the recovery record", ErrBadSignature)
	}
	var pb netmapv1.RecoveryRecord
	if err := proto.Unmarshal(record, &pb); err != nil {
		return Recovery{}, fmt.Errorf("%w: recovery record: %v", ErrMalformed, err)
	}
	r := Recovery{KeyEpoch: pb.GetKeyEpoch(), SigningKey: bytes.Clone(pb.GetSigningPublicKey())}
	if r.SpaceID, err = toArray[SpaceID]("space id", pb.GetSpaceId()); err == nil {
		err = r.wellFormed()
	}
	if err != nil {
		return Recovery{}, fmt.Errorf("%w: recovery record: %v", ErrMalformed, err)
	}
	return r, nil
}

func (r Recovery) wellFormed() error {
	switch {
	case r.SpaceID.IsZero():
		return errors.New("space id is zero")
	case r.KeyEpoch == 0:
		return errors.New("key epoch is zero")
	case len(r.SigningKey) != ed25519.PublicKeySize:
		return fmt.Errorf("signing key of %d bytes", len(r.SigningKey))
	}
	return nil
}

// checkRecovery holds a header against the record that came with it, nil for none:
// the first signing key needs none, every other one its own.
func (h *Header) checkRecovery(signed []byte) error {
	if signed == nil {
		if h.KeyEpoch != 0 {
			return fmt.Errorf("%w: key epoch %d without a recovery record", ErrMalformed, h.KeyEpoch)
		}
		return nil
	}
	r, err := OpenRecovery(signed, h.RecoveryKey)
	if err != nil {
		return err
	}
	if r.SpaceID != h.SpaceID || r.KeyEpoch != h.KeyEpoch || !r.SigningKey.Equal(h.SigningKey) {
		return fmt.Errorf("%w: the recovery record is for another map", ErrMalformed)
	}
	return nil
}
