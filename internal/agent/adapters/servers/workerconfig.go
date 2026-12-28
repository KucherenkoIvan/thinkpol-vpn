package servers

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// WorkerConfig comes over the worker's control socket, never through a file: the
// worker runs as an unprivileged user in its own mount namespace and can't read the
// node's files.
type WorkerConfig struct {
	Keys  keyfile.NodeKeys
	Trust netmap.Trust
	// The worker verifies Map again.
	Map []byte
	// Allowed is what of Map the worker runs: the supervisor can't cut a
	// signed map itself.
	Allowed   domain.Allowed
	Interface string
	// LossRedial and Defaults are config.json's: of Defaults only the timings of links
	// travel, as a node that runs closed off has no others.
	LossRedial       map[string]path.LossRedial
	Defaults         domain.Choices
	TransportOptions map[string]json.RawMessage
	// The node picks DNSUpstreams (Spaces.workerUpstreams); the worker
	// never falls back to others (docs/design/routing.md "Upstreams").
	DNS          bool
	DNSUpstreams []netip.AddrPort
	// EgressInterface: the server has one.
	EgressInterface bool
}

// workerConfigVersion changes with the encoding; supervisor and worker are
// always one build, so a mismatch is a bug, refused.
const workerConfigVersion = 13

// workerConfigJSON is the worker socket's own encoding, not a key file's; it
// changes with workerConfigVersion only.
type workerConfigJSON struct {
	Version         int                          `json:"version"`
	NodeID          string                       `json:"node-id"`
	MapKey          string                       `json:"map-key"`
	WireGuardKey    string                       `json:"wireguard-key"`
	SpaceID         string                       `json:"space-id"`
	SigningKey      string                       `json:"signing-key"`
	RecoveryKey     string                       `json:"recovery-key"`
	Map             []byte                       `json:"map"`
	Allowed         domain.Allowed               `json:"allowed"`
	Interface       string                       `json:"interface"`
	LossRedial      map[string]path.LossRedial   `json:"loss-redial"`
	RedialInterval  *time.Duration               `json:"redial-interval"`
	Links           map[string]netmap.LinkTiming `json:"links"`
	Options         map[string]json.RawMessage   `json:"transport-options"`
	DNS             bool                         `json:"dns"`
	DNSUpstreams    []netip.AddrPort             `json:"dns-upstreams"`
	EgressInterface bool                         `json:"egress-interface"`
}

// String keeps the keys out of logs.
func (c WorkerConfig) String() string {
	return fmt.Sprintf("WorkerConfig(%v, space %v, map %d bytes)", c.Keys, c.Trust.SpaceID, len(c.Map))
}

func (c WorkerConfig) Encode() ([]byte, error) {
	return json.Marshal(workerConfigJSON{
		Version:         workerConfigVersion,
		NodeID:          c.Keys.ID.String(),
		MapKey:          hex.EncodeToString(c.Keys.Map[:]),
		WireGuardKey:    hex.EncodeToString(c.Keys.WireGuard[:]),
		SpaceID:         c.Trust.SpaceID.String(),
		SigningKey:      hex.EncodeToString(c.Trust.SigningKey),
		RecoveryKey:     hex.EncodeToString(c.Trust.RecoveryKey),
		Map:             c.Map,
		Allowed:         c.Allowed,
		Interface:       c.Interface,
		LossRedial:      c.LossRedial,
		RedialInterval:  c.Defaults.RedialInterval,
		Links:           c.Defaults.Links,
		Options:         c.TransportOptions,
		DNS:             c.DNS,
		DNSUpstreams:    c.DNSUpstreams,
		EgressInterface: c.EgressInterface,
	})
}

func DecodeWorkerConfig(b []byte) (WorkerConfig, error) {
	var j workerConfigJSON
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&j); err != nil {
		return WorkerConfig{}, fmt.Errorf("worker config: %w", err)
	}
	if j.Version != workerConfigVersion {
		return WorkerConfig{}, fmt.Errorf("worker config version %d, want %d", j.Version, workerConfigVersion)
	}
	var c WorkerConfig
	var errs []error
	var err error
	if c.Keys.ID, err = netmap.ParseNodeID(j.NodeID); err != nil || c.Keys.ID.IsZero() {
		errs = append(errs, errors.New("node-id"))
	}
	if c.Keys.Map, err = netmap.ParseNodePrivateKey(j.MapKey); err != nil {
		errs = append(errs, errors.New("map-key"))
	}
	if c.Keys.WireGuard, err = netmap.ParseWireGuardPrivateKey(j.WireGuardKey); err != nil {
		errs = append(errs, errors.New("wireguard-key"))
	}
	if c.Trust.SpaceID, err = netmap.ParseSpaceID(j.SpaceID); err != nil || c.Trust.SpaceID.IsZero() {
		errs = append(errs, errors.New("space-id"))
	}
	for _, k := range []struct {
		name, hex string
		to        *ed25519.PublicKey
	}{{"signing-key", j.SigningKey, &c.Trust.SigningKey}, {"recovery-key", j.RecoveryKey, &c.Trust.RecoveryKey}} {
		b, err := hex.DecodeString(k.hex)
		if err != nil || len(b) != ed25519.PublicKeySize {
			errs = append(errs, errors.New(k.name))
			continue
		}
		*k.to = b
	}
	if len(errs) > 0 {
		return WorkerConfig{}, fmt.Errorf("worker config: bad %w", errors.Join(errs...))
	}
	c.Map, c.Allowed, c.Interface = j.Map, j.Allowed, j.Interface
	c.LossRedial, c.TransportOptions = j.LossRedial, j.Options
	c.Defaults = domain.Choices{RedialInterval: j.RedialInterval, Links: j.Links}
	c.DNS, c.DNSUpstreams, c.EgressInterface = j.DNS, j.DNSUpstreams, j.EgressInterface
	return c, nil
}

// SameNode: a worker keeps its keys and trust for life.
func (c WorkerConfig) SameNode(o WorkerConfig) bool {
	return c.Keys == o.Keys && c.Trust.SpaceID == o.Trust.SpaceID &&
		c.Trust.SigningKey.Equal(o.Trust.SigningKey) && c.Trust.RecoveryKey.Equal(o.Trust.RecoveryKey)
}
