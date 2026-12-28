package worker

import (
	"context"
	"crypto/sha256"
	"errors"
	"net"
	"net/netip"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var ErrUnsupported = errors.New("worker: needs Linux")

type Session struct {
	Space netmap.SpaceID
	// Interface is the namespace's end of the veth pair to the root
	// namespace, up with Addrs and default routes via Gateways (one per
	// family).
	Interface string
	Addrs     []netip.Prefix
	Gateways  []netip.Addr
	// Config delivers the current configuration first, then each change; an
	// older pending one is dropped.
	Config <-chan []byte
	// Listeners delivers the current set first, then each change, latest-wins.
	// A listener keeps its SharedListener for as long as it is listed.
	Listeners   <-chan []SharedListener
	SharedDrops func() SharedDrops
	// SharedCounters delivers, every few seconds and latest-wins, what the
	// shared listeners did for this space.
	SharedCounters <-chan ipc.SharedCounters
	// ReportAsked delivers each time the supervisor wants to know how the data
	// plane does; Report answers.
	ReportAsked <-chan struct{}
	Report      func(b []byte) error
	// Problems delivers what the supervisor says is wrong with the server, latest-wins.
	Problems <-chan []byte
	// HandMap gives the supervisor a newer map a peer handed over; the
	// supervisor checks it itself.
	HandMap func(envelope []byte) error
	// AllowP2P lets the UDP socket on port from send to addresses learned from a
	// peer, until release. It fails if all are refused; what is sent to one of several
	// that is refused goes nowhere.
	AllowP2P func(ctx context.Context, from uint16, to []netip.AddrPort) (release func(), err error)
	// Kept holds what the space's last process saved, once the first config is delivered.
	Kept *Kept
	// Programs delivers each start and end of a transport's program.
	Programs <-chan Program
	// Seeds holds each blob before the config whose map names it is delivered.
	Seeds *Seeds
}

// Program is one that runs, with a connection to it that the receiver owns, or one
// that doesn't, with Conn nil and Why.
type Program struct {
	Transport string
	Conn      net.Conn
	Why       string
}

// Kept is what a worker keeps for the space's next process, in the supervisor's care.
type Kept struct {
	save func(b []byte)

	mu sync.Mutex
	b  []byte
}

func (k *Kept) Load() []byte {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.b
}

func (k *Kept) Save(b []byte) { k.save(b) }

// Seeds hold blob seeds by the SHA-256 of their content; the data plane
// checks them against its map before use.
type Seeds struct {
	mu sync.Mutex
	m  map[[32]byte][]byte
}

func NewSeeds() *Seeds { return &Seeds{m: map[[32]byte][]byte{}} }

func (s *Seeds) Add(b []byte) {
	s.mu.Lock()
	s.m[sha256.Sum256(b)] = b
	s.mu.Unlock()
}

func (s *Seeds) Get(sha [32]byte) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[sha]
}

func (s *Seeds) Retain(keep func(sha [32]byte) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for sha := range s.m {
		if !keep(sha) {
			delete(s.m, sha)
		}
	}
}

func (s *Seeds) Hashes() [][32]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][32]byte, 0, len(s.m))
	for sha := range s.m {
		out = append(out, sha)
	}
	return out
}

// Serve runs a space's data plane until ctx ends. Returning early, even without
// an error, ends the worker, and the supervisor restarts it.
type Serve func(ctx context.Context, s Session) error

// Idle is a worker for tests of the sandbox and the supervisor.
func Idle(ctx context.Context, _ Session) error {
	<-ctx.Done()
	return nil
}
