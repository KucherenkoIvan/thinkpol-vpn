package netmap

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	mrand "math/rand/v2"
	"net/netip"
	"strconv"

	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	netmapv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/netmap/v1"
)

// Every format keeps the format number and the header, with its layout, where
// format 1 had them (fields 1 and 2 of the body), so any node can tell which
// space and version a newer envelope is of. Fields that older nodes may ignore
// are added without a bump. Those they must not ignore are rolled out per
// section ([SectionReader]). Format 2 has the five switches in place of a
// node's kind. Nothing reads format 1: a node moved across by a cutover, its
// binary and its map replaced together.

const (
	// Format is the number of the one format that this package reads and writes.
	Format = 2
	// MaxEnvelopeSize is the length in bytes of the longest map.
	MaxEnvelopeSize = 16 << 20
	// MaxVersion is the highest version that [Build] gives a map. It is exact in a float64,
	// for JSON and JavaScript.
	MaxVersion = 1 << 53

	// signatureContext is an Ed25519ctx context. The recovery key signs with
	// another one, so neither signature can be passed off as the other.
	signatureContext = "thinkpol-vpn netmap v1"
)

var (
	// ErrMalformed: the bytes are no map, or one that breaks the format's rules.
	ErrMalformed = errors.New("netmap: malformed map")
	// ErrBadSignature: the key that is trusted didn't sign it.
	ErrBadSignature = errors.New("netmap: bad signature")
	// ErrUnsupportedFormat: the map is of another format than [Format], or the section needs
	// a newer reader than [SectionReader]. A newer version of the program may read it.
	ErrUnsupportedFormat = errors.New("netmap: unsupported map format")
	// ErrNotRecipient: the map has no section for the key. The node isn't in the space, or
	// no more.
	ErrNotRecipient = errors.New("netmap: no section for this node key")
	// ErrOtherSpace: the map is of another space than the one trusted or running.
	ErrOtherSpace = errors.New("netmap: map of another space")
	// ErrKeysChanged: another recovery key, or another signing key in the same key epoch.
	ErrKeysChanged = errors.New("netmap: space keys changed")
	// ErrNotNewer: the map is as old as the running one, or older.
	ErrNotNewer = errors.New("netmap: map version not newer")
	// ErrInvalidContents: [Build] or [SignRecovery] was given what no map may have.
	ErrInvalidContents = errors.New("netmap: invalid map contents")
	// ErrUnverified: a *Map that didn't come from [Verify] or [Map.Next].
	ErrUnverified = errors.New("netmap: map not verified")

	errSectionsExceedEnvelope = errors.New("the sections alone exceed the envelope size limit")
)

// Trust is what [Verify] checks a map against. A node gets its first one with its keys or its
// invitation; [Map.Trust] is the one after a map.
type Trust struct {
	SpaceID SpaceID // zero: any space
	// SigningKey must be set. With a RecoveryKey it may be an old one: the map brings the
	// record that names its own.
	SigningKey  ed25519.PublicKey
	RecoveryKey ed25519.PublicKey // empty: any, and only SigningKey may have signed
}

// Header is the part of a map that anybody can read who has its bytes.
type Header struct {
	SpaceID SpaceID
	// KeyEpoch is 0 for the space's first signing key and grows with every
	// [Recovery]; maps are ordered by (KeyEpoch, Version).
	KeyEpoch    uint64
	Version     uint64
	SigningKey  ed25519.PublicKey
	RecoveryKey ed25519.PublicKey
	// Blobs are all the lists, of addresses or of sites, that the space uses, without their names.
	Blobs []BlobRef
}

// Order is the key epoch and the version in one number, higher for a newer map. Either counts
// as the highest from 2^32-1 on, so give maps lower ones.
func (h Header) Order() uint64 {
	return min(h.KeyEpoch, math.MaxUint32)<<32 | min(h.Version, math.MaxUint32)
}

// BlobKind is what a list has in it.
type BlobKind uint8

const (
	BlobGeoIP   BlobKind = iota + 1 // IP addresses, in the encoding of package lists
	BlobGeoSite                     // sites' names, which this version can't read: a rule on them matches nothing
)

func (k BlobKind) known() bool { return k == BlobGeoIP || k == BlobGeoSite }

// String is the kind as it stands in rules: "geoip" or "geosite".
func (k BlobKind) String() string {
	switch k {
	case BlobGeoIP:
		return "geoip"
	case BlobGeoSite:
		return "geosite"
	}
	return "BlobKind(" + strconv.Itoa(int(k)) + ")"
}

const (
	// MaxBlobSize is the length in bytes of the longest list a node takes. Real ones have a
	// few hundred KB.
	MaxBlobSize = 16 << 20
	// ServerMaxHeldSize is the most that all of a header's lists together may have, as a node
	// that serves others holds them in memory. Build doesn't check it: the caller does.
	ServerMaxHeldSize = 16 << 20
)

// BlobRef names a list by its content. The list itself, a blob, isn't in the map: a node gets it
// from another one.
type BlobRef struct {
	Kind   BlobKind
	SHA256 [32]byte // of the blob
	Size   uint64   // of the blob, in bytes
	// Name is what rules call the list, such as "nl". It is set in sections and empty in the
	// header.
	Name string
}

func (h Header) clone() Header {
	h.SigningKey = bytes.Clone(h.SigningKey)
	h.RecoveryKey = bytes.Clone(h.RecoveryKey)
	h.Blobs = append([]BlobRef(nil), h.Blobs...)
	return h
}

// Map is a map whose signature was checked. Only [Verify] and [Map.Next] make a usable one.
type Map struct {
	verified bool
	raw      []byte
	header   Header
	sections [][]byte
}

func (m *Map) usable() error {
	if m == nil || !m.verified {
		return ErrUnverified
	}
	return nil
}

// Header returns a copy of the map's public part.
func (m *Map) Header() Header {
	if m.usable() != nil {
		return Header{}
	}
	return m.header.clone()
}

// Trust returns what to check later maps of the space against: this map's keys.
func (m *Map) Trust() Trust {
	if m.usable() != nil {
		return Trust{}
	}
	h := m.header.clone()
	return Trust{SpaceID: h.SpaceID, SigningKey: h.SigningKey, RecoveryKey: h.RecoveryKey}
}

// Bytes returns a copy of the bytes that [Verify] was given.
func (m *Map) Bytes() []byte {
	if m.usable() != nil {
		return nil
	}
	return bytes.Clone(m.raw)
}

// SectionCount returns how many sections the map has, dummies included. It is an upper bound
// of the number of nodes.
func (m *Map) SectionCount() int {
	if m.usable() != nil {
		return 0
	}
	return len(m.sections)
}

// Next verifies the bytes of another map against m's [Trust] and returns it if [Accept] takes it
// after m. A map from anybody can be tried: with an error, stay with m.
func (m *Map) Next(envelope []byte) (*Map, error) {
	if err := m.usable(); err != nil {
		return nil, err
	}
	candidate, err := Verify(envelope, m.Trust())
	if err != nil {
		return nil, err
	}
	if err := Accept(m, candidate); err != nil {
		return nil, err
	}
	return candidate, nil
}

// Contents is what [Build] makes a map of.
type Contents struct {
	SpaceID SpaceID
	// Version is higher than that of every map before, and not 0.
	Version     uint64
	RecoveryKey ed25519.PublicKey
	// Recovery is what [SignRecovery] made for the signing key, and nil for the space's first
	// one. The map's key epoch is the record's, else 0.
	Recovery []byte
	// Blobs are all the lists that sections name, without their names.
	Blobs      []BlobRef
	Recipients []Recipient
}

// Recipient is one node in [Contents].
type Recipient struct {
	Key     NodePublicKey // the node's map key
	Section Section
}

// hiddenStayHidden is Build's check across sections of who is linked with whom
// ([MayLink], [WithoutIngress]). No node without ingress, relay and egress may dial
// an IP a hidden node listens on or is dialed at, whatever node id the link names,
// so its address can't reach such a node under another id.
//
// A node outside the map (a shared node, used through a hosting grant) is
// checked by the builder of the map that has it.
func hiddenStayHidden(recipients []Recipient) error {
	nodes := make(map[NodeID]*NodeSettings, len(recipients))
	for i := range recipients {
		n := &recipients[i].Section.Node
		nodes[n.ID] = n
	}
	addrs := make(map[netip.Addr]bool)
	for _, r := range recipients {
		if n := &r.Section.Node; n.Hidden() {
			for _, l := range n.Listeners {
				if !l.Address.Addr().IsUnspecified() {
					addrs[l.Address.Addr()] = true
				}
			}
		}
		for _, l := range r.Section.Links {
			if to, ok := nodes[l.Peer]; ok && to.Hidden() {
				for _, e := range l.Endpoints {
					addrs[e.Address.Addr()] = true
				}
			}
		}
	}
	for i, r := range recipients {
		n := &r.Section.Node
		for _, l := range r.Section.Links {
			if to, ok := nodes[l.Peer]; ok && !MayLink(n.Switches, to.Switches) {
				return fmt.Errorf("recipient %d: linked with %v: %s", i, l.Peer, hiddenRule)
			}
			if n.ingressRelayOrEgress() {
				continue
			}
			for _, e := range l.Endpoints {
				if e.Address.IsValid() && addrs[e.Address.Addr()] {
					return fmt.Errorf("recipient %d: dials %v, a hidden node's address: %s", i, e.Address, hiddenRule)
				}
			}
		}
		for _, in := range r.Section.Inbound {
			from, ok := nodes[in.Peer]
			switch {
			case !ok:
			case !MayLink(n.Switches, from.Switches):
				return fmt.Errorf("recipient %d: linked with %v: %s", i, in.Peer, hiddenRule)
			case in.WithoutIngress && !WithoutIngress(from.Switches, n.Switches, in.Transport):
				return fmt.Errorf("recipient %d: the inbound link from %v needs ingress and says it doesn't", i, in.Peer)
			}
		}
	}
	return nil
}

const hiddenRule = "a node that relays or lets traffic out with ingress off is linked only with nodes with ingress, relay or egress on"

// placesOnce: a place is on one node.
func placesOnce(recipients []Recipient) error {
	places := make(map[NodeID]bool)
	for i, r := range recipients {
		for _, p := range r.Section.Places {
			if places[p.Node] {
				return fmt.Errorf("recipient %d: place %v is on another node too", i, p.Node)
			}
			places[p.Node] = true
		}
	}
	return nil
}

// Build returns the bytes of a map, signed with signingKey. They are other ones each time, with
// the same contents too. It refuses contents that a node couldn't use or that contradict each
// other, such as a rule for a chain that isn't there, with [ErrInvalidContents].
func Build(signingKey ed25519.PrivateKey, c Contents) ([]byte, error) {
	header, err := contentsHeader(signingKey, c)
	if err != nil {
		return nil, err
	}
	count := sectionCount(len(c.Recipients))
	if count > maxSections {
		return nil, fmt.Errorf("%w: %d sections, at most %d", ErrInvalidContents, len(c.Recipients), maxSections)
	}
	plain, err := encodeSections(c.Recipients, &header)
	if err != nil {
		return nil, err
	}
	if err := hiddenStayHidden(c.Recipients); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidContents, err)
	}
	if err := placesOnce(c.Recipients); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidContents, err)
	}
	if err := chainsEndAtExits(c.Recipients); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidContents, err)
	}
	size, err := paddedSectionSize(plain, count)
	if err != nil {
		return nil, err
	}
	sealed, err := sealSections(c.Recipients, plain, size, count)
	if err != nil {
		return nil, err
	}
	return signBody(signingKey, &header, sealed, c.Recovery)
}

func contentsHeader(signingKey ed25519.PrivateKey, c Contents) (Header, error) {
	if len(signingKey) != ed25519.PrivateKeySize {
		return Header{}, fmt.Errorf("%w: signing key of %d bytes", ErrInvalidContents, len(signingKey))
	}
	header := Header{
		SpaceID:     c.SpaceID,
		Version:     c.Version,
		SigningKey:  signingKey.Public().(ed25519.PublicKey),
		RecoveryKey: c.RecoveryKey,
		Blobs:       c.Blobs,
	}
	err := header.validate()
	if err == nil && c.Recovery != nil {
		var r Recovery
		r, err = OpenRecovery(c.Recovery, c.RecoveryKey)
		header.KeyEpoch = r.KeyEpoch
	}
	if err == nil {
		err = header.checkRecovery(c.Recovery)
	}
	if err != nil {
		return Header{}, fmt.Errorf("%w: %v", ErrInvalidContents, err)
	}
	return header, nil
}

func encodeSections(recipients []Recipient, header *Header) ([][]byte, error) {
	keys := make(map[NodePublicKey]bool, len(recipients))
	nodes := make(map[NodeID]bool, len(recipients))
	plain := make([][]byte, len(recipients))
	for i, r := range recipients {
		if err := r.Key.Check(); err != nil {
			return nil, fmt.Errorf("%w: recipient %d: %v", ErrInvalidContents, i, err)
		}
		if keys[r.Key] {
			return nil, fmt.Errorf("%w: recipient %d: key repeated", ErrInvalidContents, i)
		}
		keys[r.Key] = true
		if err := r.Section.validate(header.Blobs); err != nil {
			return nil, fmt.Errorf("%w: recipient %d: %v", ErrInvalidContents, i, err)
		}
		if nodes[r.Section.Node.ID] {
			return nil, fmt.Errorf("%w: recipient %d: node %v has two sections", ErrInvalidContents, i, r.Section.Node.ID)
		}
		nodes[r.Section.Node.ID] = true
		b, err := proto.MarshalOptions{Deterministic: true}.Marshal(sectionToProto(&r.Section, header))
		if err != nil {
			return nil, fmt.Errorf("netmap: encoding section %d: %w", i, err)
		}
		plain[i] = b
	}
	return plain, nil
}

func paddedSectionSize(plain [][]byte, count int) (int, error) {
	largest := 0
	for _, b := range plain {
		largest = max(largest, len(b))
	}
	size := sectionSize(largest)
	if size > maxSectionSize {
		return 0, fmt.Errorf("%w: a section of %d bytes, at most %d", ErrInvalidContents, largest, maxSectionSize-1)
	}
	// The sealed sections alone, with their exact framing (a SealedSection
	// field inside a Body field), are a lower bound of the envelope's size.
	// The check after signing covers the header and the outer framing.
	sealedField := protowire.SizeTag(1) + protowire.SizeBytes(size+box.AnonymousOverhead)
	if total := count * (protowire.SizeTag(3) + protowire.SizeBytes(sealedField)); total > MaxEnvelopeSize {
		return 0, fmt.Errorf("%w: %w: %d sections of %d bytes take %d bytes", ErrInvalidContents, errSectionsExceedEnvelope, count, size, total)
	}
	return size, nil
}

func sealSections(recipients []Recipient, plain [][]byte, size, count int) ([][]byte, error) {
	sealed := make([][]byte, 0, count)
	for i, r := range recipients {
		s, err := box.SealAnonymous(nil, pad(plain[i], size), (*[32]byte)(&r.Key), rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("netmap: sealing section %d: %w", i, err)
		}
		sealed = append(sealed, s)
	}
	// Dummies are real sealed boxes to throwaway keys, so they come from the
	// same distribution as real sections (random bytes wouldn't: an X25519
	// public key never has its top bit set).
	for len(sealed) < count {
		throwaway := GenerateNodeKey().Public()
		s, err := box.SealAnonymous(nil, make([]byte, size), (*[32]byte)(&throwaway), rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("netmap: sealing a dummy section: %w", err)
		}
		sealed = append(sealed, s)
	}
	var seed [32]byte
	_, _ = rand.Read(seed[:])
	mrand.New(mrand.NewChaCha8(seed)).Shuffle(len(sealed), func(i, j int) { sealed[i], sealed[j] = sealed[j], sealed[i] })
	return sealed, nil
}

// sign returns the content in field 1 and its signature in field 2.
func sign(key ed25519.PrivateKey, context string, content []byte) ([]byte, error) {
	sig, err := key.Sign(nil, content, &ed25519.Options{Context: context})
	if err != nil {
		return nil, fmt.Errorf("netmap: signing: %w", err)
	}
	b := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), content)
	return protowire.AppendBytes(protowire.AppendTag(b, 2, protowire.BytesType), sig), nil
}

func signBody(signingKey ed25519.PrivateKey, header *Header, sealed [][]byte, recovery []byte) ([]byte, error) {
	body := &netmapv1.Body{Format: Format, Header: header.toProto()}
	for _, s := range sealed {
		body.Sections = append(body.Sections, &netmapv1.SealedSection{Sealed: s})
	}
	bodyBytes, err := proto.MarshalOptions{Deterministic: true}.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("netmap: encoding the body: %w", err)
	}
	env, err := sign(signingKey, signatureContext, bodyBytes)
	if err != nil {
		return nil, err
	}
	if recovery != nil {
		env = protowire.AppendBytes(protowire.AppendTag(env, 3, protowire.BytesType), recovery)
	}
	if len(env) > MaxEnvelopeSize {
		return nil, fmt.Errorf("%w: envelope of %d bytes, at most %d", ErrInvalidContents, len(env), MaxEnvelopeSize)
	}
	return env, nil
}

// Verify checks the bytes of a map, which may come from anybody, against trust, and returns the
// map. The signing key it asks for is trust's, or with a recovery key in trust the one that the
// map's recovery record names. It doesn't compare the map with one before it: [Map.Next] does.
func Verify(envelope []byte, trust Trust) (*Map, error) {
	// The signature over the exact body bytes is checked before anything inside is decoded.
	if len(trust.SigningKey) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("netmap: trusted signing key of %d bytes", len(trust.SigningKey))
	}
	if len(envelope) > MaxEnvelopeSize {
		return nil, fmt.Errorf("%w: envelope of %d bytes, at most %d", ErrMalformed, len(envelope), MaxEnvelopeSize)
	}
	// The caller may change its buffer at any time.
	envelope = bytes.Clone(envelope)
	body, sig, recovery, err := parseEnvelope(envelope)
	if err != nil {
		return nil, err
	}
	signingKey := trust.SigningKey
	if recovery != nil && len(trust.RecoveryKey) != 0 {
		r, err := OpenRecovery(recovery, trust.RecoveryKey)
		if err != nil {
			return nil, err
		}
		signingKey = r.SigningKey
	}
	if ed25519.VerifyWithOptions(signingKey, body, sig, &ed25519.Options{Context: signatureContext}) != nil {
		return nil, ErrBadSignature
	}

	if f, err := scanVarint(body, 1); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformed, err)
	} else if f != Format {
		return nil, fmt.Errorf("%w: format %d, this node reads %d", ErrUnsupportedFormat, f, Format)
	}
	var b netmapv1.Body
	if err := proto.Unmarshal(body, &b); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	if b.GetFormat() != Format {
		return nil, fmt.Errorf("%w: format field repeated", ErrMalformed)
	}
	header, err := headerFromProto(b.GetHeader())
	if err != nil {
		return nil, fmt.Errorf("%w: header: %v", ErrMalformed, err)
	}
	if !bytes.Equal(header.SigningKey, signingKey) {
		return nil, fmt.Errorf("%w: header names another signing key", ErrMalformed)
	}
	if !trust.SpaceID.IsZero() && header.SpaceID != trust.SpaceID {
		return nil, ErrOtherSpace
	}
	if len(trust.RecoveryKey) != 0 && !bytes.Equal(header.RecoveryKey, trust.RecoveryKey) {
		return nil, fmt.Errorf("%w: another recovery key", ErrKeysChanged)
	}
	if err := header.checkRecovery(recovery); err != nil {
		return nil, err
	}

	n := len(b.GetSections())
	if !isPowerOfTwo(n) || n < minSections || n > maxSections {
		return nil, fmt.Errorf("%w: %d sections", ErrMalformed, n)
	}
	sections := make([][]byte, n)
	for i, s := range b.GetSections() {
		sections[i] = s.GetSealed()
		if len(sections[i]) != len(sections[0]) {
			return nil, fmt.Errorf("%w: sections of different lengths", ErrMalformed)
		}
	}
	if size := len(sections[0]) - box.AnonymousOverhead; !isPowerOfTwo(size) || size < minSectionSize || size > maxSectionSize {
		return nil, fmt.Errorf("%w: sections of %d bytes", ErrMalformed, len(sections[0]))
	}
	return &Map{verified: true, raw: envelope, header: header, sections: sections}, nil
}

// SpaceOf returns the space that the bytes say they are a map of, or zero. Nothing is verified:
// use it only to choose the [Trust] to verify them with.
func SpaceOf(envelope []byte) SpaceID {
	var b netmapv1.Body
	if body, _, _, err := parseEnvelope(envelope); err != nil || proto.Unmarshal(body, &b) != nil {
		return SpaceID{}
	}
	id, _ := toArray[SpaceID]("space id", b.GetHeader().GetSpaceId())
	return id
}

// parseEnvelope accepts only a canonical envelope, and doesn't copy. recovery is
// nil in one without a record.
func parseEnvelope(b []byte) (body, sig, recovery []byte, err error) {
	body, sig, rest, err := parseSigned(b)
	if err == nil && len(rest) > 0 {
		recovery, rest, err = consumeBytesField(rest, 3)
	}
	if err == nil && len(rest) > 0 {
		err = fmt.Errorf("%w: trailing bytes after the recovery record", ErrMalformed)
	}
	return body, sig, recovery, err
}

// parseSigned reads what sign wrote.
func parseSigned(b []byte) (content, sig, rest []byte, err error) {
	if content, b, err = consumeBytesField(b, 1); err != nil {
		return nil, nil, nil, err
	}
	if sig, b, err = consumeBytesField(b, 2); err != nil {
		return nil, nil, nil, err
	}
	if len(sig) != ed25519.SignatureSize {
		return nil, nil, nil, fmt.Errorf("%w: signature of %d bytes", ErrMalformed, len(sig))
	}
	return content, sig, b, nil
}

func consumeBytesField(b []byte, want protowire.Number) (value, rest []byte, err error) {
	num, typ, n := protowire.ConsumeTag(b)
	if n < 0 || num != want || typ != protowire.BytesType || n != protowire.SizeTag(num) {
		return nil, nil, fmt.Errorf("%w: field %d missing or not canonical", ErrMalformed, want)
	}
	b = b[n:]
	value, n = protowire.ConsumeBytes(b)
	if n < 0 || n != protowire.SizeBytes(len(value)) {
		return nil, nil, fmt.Errorf("%w: field %d not canonical", ErrMalformed, want)
	}
	return value, b[n:], nil
}

// Open returns the section sealed to key's public half. It is [ErrNotRecipient] if there is none.
// The section is well formed, but the rules that only [Build] applies aren't checked again.
func (m *Map) Open(key NodePrivateKey) (Section, error) {
	if err := m.usable(); err != nil {
		return Section{}, err
	}
	pub := key.Public()
	var plain []byte
	opened := 0
	// Every section is tried, so a map carrying two sections for one key is
	// caught rather than read inconsistently.
	for _, s := range m.sections {
		if p, ok := box.OpenAnonymous(nil, s, (*[32]byte)(&pub), (*[32]byte)(&key)); ok {
			plain = p
			opened++
		}
	}
	switch {
	case opened == 0:
		return Section{}, ErrNotRecipient
	case opened > 1:
		return Section{}, fmt.Errorf("%w: %d sections for one key", ErrMalformed, opened)
	}
	content, err := unpad(plain)
	if err != nil {
		return Section{}, fmt.Errorf("%w: section: %v", ErrMalformed, err)
	}
	needs, err := scanVarint(content, 1)
	switch {
	case err != nil:
		return Section{}, fmt.Errorf("%w: section: %v", ErrMalformed, err)
	case needs == 0:
		return Section{}, fmt.Errorf("%w: section without a reader version", ErrMalformed)
	case needs > SectionReader:
		return Section{}, fmt.Errorf("%w: section needs reader %d, this node reads %d", ErrUnsupportedFormat, needs, SectionReader)
	}
	var pb netmapv1.Section
	if err := proto.Unmarshal(content, &pb); err != nil {
		return Section{}, fmt.Errorf("%w: section: %v", ErrMalformed, err)
	}
	h := &m.header
	if uint64(pb.GetMinReader()) != needs || !bytes.Equal(pb.GetSpaceId(), h.SpaceID[:]) ||
		pb.GetKeyEpoch() != h.KeyEpoch || pb.GetMapVersion() != h.Version {
		return Section{}, fmt.Errorf("%w: section belongs to another map", ErrMalformed)
	}
	s, err := sectionFromProto(&pb)
	if err == nil {
		err = s.wellFormed()
	}
	switch {
	case errors.Is(err, ErrUnsupportedFormat):
		return Section{}, err
	case err != nil:
		return Section{}, fmt.Errorf("%w: section: %v", ErrMalformed, err)
	}
	s.MinReader = uint32(needs)
	return s, nil
}

// Accept returns nil if candidate may follow current: a map of the same space and recovery key,
// with a higher key epoch, or in the same epoch with the same signing key and a higher version.
// Both must come from [Verify], which has checked the signatures. Any map may follow a nil one.
func Accept(current, candidate *Map) error {
	if err := candidate.usable(); err != nil {
		return err
	}
	if current == nil {
		return nil
	}
	if err := current.usable(); err != nil {
		return err
	}
	cur, cand := &current.header, &candidate.header
	if cand.SpaceID != cur.SpaceID {
		return ErrOtherSpace
	}
	switch {
	case !bytes.Equal(cand.RecoveryKey, cur.RecoveryKey):
		return ErrKeysChanged
	case cand.KeyEpoch < cur.KeyEpoch:
		return fmt.Errorf("%w: key epoch %d, running %d", ErrNotNewer, cand.KeyEpoch, cur.KeyEpoch)
	case cand.KeyEpoch > cur.KeyEpoch:
		return nil
	case !bytes.Equal(cand.SigningKey, cur.SigningKey):
		return ErrKeysChanged
	case cand.Version <= cur.Version:
		return fmt.Errorf("%w: version %d, running %d", ErrNotNewer, cand.Version, cur.Version)
	}
	return nil
}

func (h *Header) wellFormed() error {
	if h.SpaceID.IsZero() {
		return errors.New("space id is zero")
	}
	if h.Version == 0 {
		return errors.New("version is zero")
	}
	if len(h.SigningKey) != ed25519.PublicKeySize {
		return fmt.Errorf("signing key of %d bytes", len(h.SigningKey))
	}
	if len(h.RecoveryKey) != ed25519.PublicKeySize {
		return fmt.Errorf("recovery key of %d bytes", len(h.RecoveryKey))
	}
	if bytes.Equal(h.SigningKey, h.RecoveryKey) {
		return errors.New("signing and recovery keys are the same key")
	}
	return blobsWellFormed(h.Blobs)
}

func (h *Header) validate() error {
	if err := h.wellFormed(); err != nil {
		return err
	}
	if h.Version > MaxVersion {
		return fmt.Errorf("version %d above %d", h.Version, uint64(MaxVersion))
	}
	for _, b := range h.Blobs {
		if !b.Kind.known() {
			return fmt.Errorf("blob %x: kind %v", b.SHA256, b.Kind)
		}
		if b.Name != "" {
			return fmt.Errorf("blob %x: named in the header", b.SHA256)
		}
	}
	return nil
}

func (h *Header) toProto() *netmapv1.Header {
	return &netmapv1.Header{
		SpaceId:           bytes.Clone(h.SpaceID[:]),
		KeyEpoch:          h.KeyEpoch,
		Version:           h.Version,
		SigningPublicKey:  h.SigningKey,
		RecoveryPublicKey: h.RecoveryKey,
		Blobs:             blobsToProto(h.Blobs),
	}
}

func headerFromProto(pb *netmapv1.Header) (Header, error) {
	var h Header
	if pb == nil {
		return h, errors.New("missing")
	}
	var err error
	if h.SpaceID, err = toArray[SpaceID]("space id", pb.GetSpaceId()); err != nil {
		return h, err
	}
	h.KeyEpoch = pb.GetKeyEpoch()
	h.Version = pb.GetVersion()
	h.SigningKey = bytes.Clone(pb.GetSigningPublicKey())
	h.RecoveryKey = bytes.Clone(pb.GetRecoveryPublicKey())
	if h.Blobs, err = blobsFromProto(pb.GetBlobs()); err != nil {
		return h, err
	}
	return h, h.wellFormed()
}

// scanVarint doesn't decode the rest of the message, which a newer layout may
// lay out differently. An absent field reads as 0.
func scanVarint(b []byte, num protowire.Number) (uint64, error) {
	for len(b) > 0 {
		n, typ, l := protowire.ConsumeTag(b)
		if l < 0 {
			return 0, protowire.ParseError(l)
		}
		b = b[l:]
		if n == num && typ == protowire.VarintType {
			v, l := protowire.ConsumeVarint(b)
			if l < 0 {
				return 0, protowire.ParseError(l)
			}
			return v, nil
		}
		l = protowire.ConsumeFieldValue(n, typ, b)
		if l < 0 {
			return 0, protowire.ParseError(l)
		}
		b = b[l:]
	}
	return 0, nil
}
