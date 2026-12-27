package direct

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	// maxOffered is how many addresses an end offers, and takes from the other.
	maxOffered = 8
	// maxAllowed is with those that prove the secret from elsewhere. A link whose
	// far end moved past it dies, and is dialed again.
	maxAllowed = maxOffered + 4
)

// socket is one attempt's, and then its link's. To the far end's addresses it
// writes only once Allow let it.
type socket struct {
	transport.BatchConn
	ctx    context.Context // until it is closed
	cancel context.CancelFunc
	allow  func(ctx context.Context, to []netip.AddrPort) (release func(), err error)

	mu       sync.RWMutex
	allowed  map[netip.AddrPort]bool // false: asked for, or refused
	releases []func()
	closed   bool
}

func (t *Transport) newSocket(ctx context.Context, port uint16) (*socket, error) {
	pc, err := t.o.Listen(ctx, port)
	if err != nil {
		return nil, fmt.Errorf("direct: a socket: %w", err)
	}
	s := &socket{BatchConn: pc, allowed: map[netip.AddrPort]bool{}}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.allow = func(ctx context.Context, to []netip.AddrPort) (func(), error) { return t.o.Allow(ctx, s.port(), to) }
	return s, nil
}

func (s *socket) port() uint16 { return addrPort(s.LocalAddr()).Port() }

// addrPort is the zero AddrPort for what isn't a UDP address.
func addrPort(a net.Addr) netip.AddrPort {
	ua, ok := a.(*net.UDPAddr)
	if !ok {
		return netip.AddrPort{}
	}
	ap := ua.AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

// admit asks for the addresses not asked for yet, and returns whether the socket
// may reach any.
func (s *socket) admit(ctx context.Context, to []netip.AddrPort) (bool, error) {
	return s.grant(ctx, s.claim(to))
}

func (s *socket) claim(to []netip.AddrPort) (claimed []netip.AddrPort) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range to {
		if _, known := s.allowed[a]; !known && len(s.allowed) < maxAllowed {
			s.allowed[a] = false
			claimed = append(claimed, a)
		}
	}
	return claimed
}

func (s *socket) grant(ctx context.Context, claimed []netip.AddrPort) (bool, error) {
	var err error
	if len(claimed) > 0 {
		var release func()
		if release, err = s.allow(ctx, claimed); err == nil {
			s.onClose(release)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range claimed {
		s.allowed[a] = err == nil
	}
	for _, ok := range s.allowed {
		if ok {
			return true, err
		}
	}
	return false, err
}

// onClose runs f once the socket is closed, at once if it already is.
func (s *socket) onClose(f func()) {
	s.mu.Lock()
	closed := s.closed
	if !closed {
		s.releases = append(s.releases, f)
	}
	s.mu.Unlock()
	if closed {
		f()
	}
}

// WriteBatch to an address that isn't known asks for it first, without holding up
// the caller. Callers write only to addresses offered inside the tunnel, or that
// proved the secret.
func (s *socket) WriteBatch(ds [][]byte, to net.Addr) error {
	a := addrPort(to)
	s.mu.RLock()
	allowed, known := s.allowed[a]
	s.mu.RUnlock()
	if allowed {
		return s.BatchConn.WriteBatch(ds, to)
	}
	if known {
		return nil // lost, as on the network
	}
	claimed := s.claim([]netip.AddrPort{a})
	if len(claimed) == 0 {
		return nil
	}
	held := make([][]byte, len(ds))
	for i, d := range ds {
		held[i] = bytes.Clone(d)
	}
	go func() {
		if _, err := s.grant(s.ctx, claimed); err == nil {
			_ = s.BatchConn.WriteBatch(held, to)
		}
	}()
	return nil
}

func (s *socket) Close() error {
	s.mu.Lock()
	releases := s.releases
	first := !s.closed
	s.closed, s.releases = true, nil
	s.mu.Unlock()
	if !first {
		return nil
	}
	s.cancel()
	err := s.BatchConn.Close()
	for _, release := range releases {
		release()
	}
	return err
}

// often is between two packets to one address: a few a second, without a rhythm.
func often() time.Duration {
	return 150*time.Millisecond + rand.N(200*time.Millisecond) //nolint:gosec // timing spread, not a secret
}
