package meeting

import (
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/curve25519"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type kind byte

const (
	request kind = 1
	answer  kind = 2
)

// note is as long whatever it holds.
type note struct {
	kind   kind
	at     time.Time
	secret [32]byte // a request's
	addrs  []netip.AddrPort
}

const (
	maxAddrs  = 8 // direct's
	addrSize  = 4 + 2
	plainSize = 1 + 8 + 32 + 1 + maxAddrs*addrSize
	noteSize  = chacha20poly1305.NonceSizeX + plainSize + chacha20poly1305.Overhead
)

// keys are of the notes of one kind, one way.
type keys struct {
	name, seal [32]byte
}

func deriveKeys(secret []byte, info string) (k keys) {
	b, err := hkdf.Key(sha256.New, secret, nil, info, len(k.name)+len(k.seal))
	if err != nil {
		panic(err) // only for more than 8160 bytes
	}
	copy(k.name[:], b)
	copy(k.seal[:], b[len(k.name):])
	return k
}

// requestKeys are for notes from the machine with the WireGuard key asking to that with
// asked; own is one of the two's, and other the other.
func requestKeys(own netmap.WireGuardPrivateKey, other, asking, asked netmap.WireGuardKey) (keys, error) {
	shared, err := curve25519.X25519(own[:], other[:])
	if err != nil {
		return keys{}, fmt.Errorf("meeting: the peer's WireGuard key: %w", err)
	}
	return deriveKeys(shared, "thinkpol meeting request"+string(asking[:])+string(asked[:])), nil
}

// answerKeys are for the one answer to a request with secret.
func (k keys) answerKeys(secret [32]byte) keys {
	return deriveKeys(slices.Concat(k.seal[:], secret[:]), "thinkpol meeting answer")
}

const day = 24 * time.Hour

// nameAt is a request's at t.
func (k keys) nameAt(t time.Time) string {
	m := hmac.New(sha256.New, k.name[:])
	_ = binary.Write(m, binary.BigEndian, t.Unix()/int64(day/time.Second))
	return hex.EncodeToString(m.Sum(nil))
}

// answerName: an answer's keys are of that answer alone.
func (k keys) answerName() string { return hex.EncodeToString(k.name[:]) }

func (k keys) sealNote(n note) []byte {
	b := make([]byte, 0, plainSize)
	b = append(b, byte(n.kind))
	b = binary.BigEndian.AppendUint64(b, uint64(n.at.UnixNano())) //nolint:gosec // back again in openNote
	b = append(b, n.secret[:]...)
	addrs := n.addrs[:min(len(n.addrs), maxAddrs)]
	b = append(b, byte(len(addrs)))
	for _, a := range addrs {
		ip := a.Addr().As4()
		b = binary.BigEndian.AppendUint16(append(b, ip[:]...), a.Port())
	}
	b = b[:plainSize]
	nonce := make([]byte, chacha20poly1305.NonceSizeX, noteSize)
	_, _ = rand.Read(nonce)
	return k.aead().Seal(nonce, nonce, b, nil)
}

// openNote's ok is false for a note that who has k didn't make.
func (k keys) openNote(b []byte) (n note, ok bool) {
	if len(b) != noteSize {
		return n, false
	}
	b, err := k.aead().Open(nil, b[:chacha20poly1305.NonceSizeX], b[chacha20poly1305.NonceSizeX:], nil)
	if err != nil {
		return n, false
	}
	n.kind = kind(b[0])
	n.at = time.Unix(0, int64(binary.BigEndian.Uint64(b[1:]))) //nolint:gosec // see sealNote
	copy(n.secret[:], b[9:])
	count := int(b[41])
	if count > maxAddrs {
		return n, false
	}
	for b = b[42:]; count > 0; count-- {
		n.addrs = append(n.addrs, netip.AddrPortFrom(netip.AddrFrom4([4]byte(b)), binary.BigEndian.Uint16(b[4:])))
		b = b[addrSize:]
	}
	return n, true
}

func (k keys) aead() cipher.AEAD {
	a, err := chacha20poly1305.NewX(k.seal[:])
	if err != nil {
		panic(err) // only for a key of another size
	}
	return a
}
