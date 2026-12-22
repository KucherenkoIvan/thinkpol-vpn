package blobs

import (
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

var (
	ErrMismatch = errors.New("blobs: content does not match the map's reference")
	// ErrUndecodable is a blob that matches its reference but is no valid
	// blob of its kind: the map names a bad blob, so no peer can do better.
	ErrUndecodable = errors.New("blobs: the map's blob is not a valid blob of its kind")
)

// Check passes blobs of kinds this node doesn't know by hash alone: it holds and
// passes them on without reading them.
func Check(ref netmap.BlobRef, data []byte) error {
	if uint64(len(data)) != ref.Size || sha256.Sum256(data) != ref.SHA256 {
		return ErrMismatch
	}
	if ref.Kind == netmap.BlobGeoIP {
		if _, err := lists.Decode(data); err != nil {
			return fmt.Errorf("%w: %w", ErrUndecodable, err)
		}
	}
	return nil
}
