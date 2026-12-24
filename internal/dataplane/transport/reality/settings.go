package reality

import (
	"crypto/ecdh"
	"crypto/rand"
	"fmt"
	"net/netip"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

const (
	Name        = linksettings.Reality
	ShortIDSize = linksettings.ShortIDSize
	KeySize     = linksettings.KeySize
)

var ErrSettings = linksettings.ErrReality

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrSettings, fmt.Sprintf(format, args...))
}

type shortID [ShortIDSize]byte

type listenSettings struct {
	// keys are the current one and the one before; without one before, a key
	// nobody knows, so that a hello takes as long to decide on every server.
	keys   [2]*ecdh.PrivateKey
	target netip.AddrPort
	names  map[string]bool
	window time.Duration
}

func parseListen(b []byte) (listenSettings, error) {
	var pb transportv1.RealityListenSettings
	if err := proto.Unmarshal(b, &pb); err != nil {
		return listenSettings{}, invalid("listener settings: %v", err)
	}
	var s listenSettings
	previous := pb.GetPreviousPrivateKey()
	if len(previous) == 0 {
		previous = make([]byte, KeySize)
		_, _ = rand.Read(previous) // never fails
	}
	var err error
	for i, b := range [][]byte{pb.GetPrivateKey(), previous} {
		if len(b) != KeySize {
			return s, invalid("a private key is %d bytes, not %d", len(b), KeySize)
		}
		if s.keys[i], err = ecdh.X25519().NewPrivateKey(b); err != nil {
			return s, invalid("private key: %v", err)
		}
	}
	if s.target, err = linksettings.ParseEndpoint(pb.GetTarget()); err != nil {
		return s, invalid("target: %v", err)
	}
	if len(pb.GetServerNames()) == 0 {
		return s, invalid("no server names")
	}
	s.names = make(map[string]bool, len(pb.GetServerNames()))
	for _, n := range pb.GetServerNames() {
		if n == "" {
			return s, invalid("an empty server name")
		}
		s.names[n] = true
	}
	s.window = time.Duration(pb.GetTimeWindowS()) * time.Second
	switch {
	case s.window == 0:
		s.window = transport.MaxClockSkew
	case s.window > transport.MaxClockSkew:
		return s, invalid("a time window of %v, at most %v", s.window, transport.MaxClockSkew)
	}
	return s, nil
}
