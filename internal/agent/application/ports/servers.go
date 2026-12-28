package ports

import (
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Workers are a server's, as the status shows them, and what serves beside them.
type Workers interface {
	Workers() []WorkerStatus
	// Report is what a space's worker says of its data plane.
	Report(space netmap.SpaceID) ([]byte, error)
	Listeners() []PublicListenerStatus
	Egress() Egress
}

type WorkerStatus struct {
	Space  netmap.SpaceID
	Ready  bool
	Starts int
	// RestartAt is when a restart after a crash is due.
	ReadySince, RestartAt time.Time
	// LastExit is a code; the supervisor's log has the detail.
	LastExit string
}

// PublicListenerStatus leaves out the listener's address.
type PublicListenerStatus struct {
	Transport                        string
	Routed, Unauthenticated, NoSpace uint64
	StreamsOverloaded                uint64
	// StreamsBoundClosed counts connections the transport closed past its
	// own bounds.
	StreamsBoundClosed uint64
	// SocketDrops counts what the kernel dropped.
	SocketDrops uint64
	// Refused counts the peer links the transport refused to route.
	Refused int
}

// Egress is how the spaces' traffic leaves a server.
type Egress struct {
	// Interface is config.json's.
	Interface string
	// Uplink is the interface it leaves by, empty without one: Err, a code, says why.
	Uplink                   string
	IPv4, IPv6               bool
	Forwarding4, Forwarding6 bool
	Err                      string
}
