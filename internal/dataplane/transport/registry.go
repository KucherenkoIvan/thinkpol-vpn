package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"
)

type ListenConfig struct {
	// Address is an IP literal and port, or empty: whether the transport can do
	// without is its own to say.
	Address string
	// Settings is the transport's own settings message.
	Settings []byte
}

type Admission struct {
	Peers Peers
	// Camouflage nil is the adapter's own default (udp drops, reality splices to
	// its target).
	Camouflage Camouflage
}

// Transport is one adapter, as the engine sees it.
type Transport interface {
	Name() string
	// Configure decodes and validates the transport's own options object
	// (transports.<name>.options), which core passes unread. A key left out keeps
	// the transport's value as built; a refused one is an *OptionError. Called
	// before the transport dials or listens; nil or empty options are {}.
	Configure(options json.RawMessage) error
	// Network is the IP protocol its links use on the wire, "udp" or "tcp", which
	// a server's firewall opens for them.
	Network() string
	Dialer() Dialer
	// DefaultTiming holds where the config sets no other.
	DefaultTiming() Timing
	Listen(ctx context.Context, cfg ListenConfig, admission Admission) (Listener, error)
	// CheckEndpoint, like CheckInbound, also refuses shaping that is invalid or
	// that the adapter can't honour.
	CheckEndpoint(endpoint string, cfg DialConfig) error
	// Listeners skip, and report, the peer links CheckInbound rejects.
	CheckInbound(pl PeerLink) error
	// Overhead is the most bytes added to a packet with shaping s, before IP and
	// UDP or TCP headers and without padding up to a bucket: MaxPacket accounts
	// for buckets.
	Overhead(s Shaping) int
}

// LinkMTUDefaulter is a datagram transport: it neither splits a packet nor learns
// the path's MTU. DefaultLinkMTU is the network MTU, IP header included, a link
// assumes when neither the map nor the node says. A transport without it (TCP
// segments its packets to fit) is budgeted on a 1500-byte network.
type LinkMTUDefaulter interface {
	DefaultLinkMTU() int
}

// SendMTULimiter is a datagram transport whose options cap the network MTU its
// links assume for what this node sends. It never raises the MTU, which only the
// map may. Zero is no cap.
type SendMTULimiter interface {
	MaxSendMTU() int
}

// SlowDialer is a Dialer that asks the far end through the tunnel, by the node's other
// links, so its dials may take longer than other transports' do.
type SlowDialer interface {
	DialTimeout() time.Duration
}

// SelfRouted is a transport whose connections aren't the machine's to route: what
// carries them has a way around the tunnel of its own, so routes and firewall open its
// endpoints to nobody.
type SelfRouted interface {
	SelfRouted()
}

// SelfListening is a transport whose links come in without a listener in the map.
type SelfListening interface {
	SelfListening()
}

type Registry struct {
	byName map[string]Transport
}

func NewRegistry(transports ...Transport) (*Registry, error) {
	r := &Registry{byName: make(map[string]Transport, len(transports))}
	for _, t := range transports {
		if _, dup := r.byName[t.Name()]; dup {
			return nil, fmt.Errorf("transport: %q registered twice", t.Name())
		}
		if err := t.DefaultTiming().check(); err != nil {
			return nil, fmt.Errorf("transport: %q: %w", t.Name(), err)
		}
		r.byName[t.Name()] = t
	}
	return r, nil
}

func (r *Registry) Get(name string) (Transport, bool) {
	t, ok := r.byName[name]
	return t, ok
}

// SelfRouted is whether name is a [SelfRouted].
func (r *Registry) SelfRouted(name string) bool {
	_, is := r.byName[name].(SelfRouted)
	return is
}

func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.byName))
	for name := range r.byName {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// PacketRouter is a datagram transport's half of a server node's shared listener
// (docs/design/server-agent.md "Server agent: one worker per space"). Anything not
// Routed never reaches a worker. Rejected lists the peer links it can't use, e.g.
// two sharing a secret (both are dropped, not one guessed).
type PacketRouter interface {
	// RouteDatagram's identity is set for every verdict but Unknown.
	RouteDatagram(d []byte) (Identity, Verdict)
	Rejected() []PeerError
}

// StreamRouter is what every public listener of a stream transport shares (the
// merged table, replay state), kept across their reopens.
type StreamRouter interface {
	Rejected() []PeerError
}

type StreamVerdict uint8

const (
	// StreamUnknown failed authentication, or was turned away before it could
	// show who it is.
	StreamUnknown StreamVerdict = iota
	// StreamUnserved authenticated, for a space the caller doesn't serve.
	StreamUnserved
	// StreamStale authenticated, but was sealed outside the clock window or
	// before the router started.
	StreamStale
	// StreamReplayed authenticated but was seen before, or the space's replay
	// memory is full and can't vouch for it.
	StreamReplayed
	StreamRouted
	// StreamBoundClosed was closed past the listener's own bounds, whatever it
	// authenticated as: a flood, or connections pinned open.
	StreamBoundClosed
)

// StreamHandoff is an authenticated connection on its way to its space's worker.
type StreamHandoff struct {
	Peer Identity
	// Consumed is what the router read from Conn.
	Conn     net.Conn
	Consumed []byte
	// Target, if set, is a connection the router opened on Conn's behalf
	// (reality's target, dialled at accept), and TargetRead what it read from it
	// and didn't pass on.
	Target     net.Conn
	TargetRead []byte
	// Learned is the router's word to the worker's ServeStream, which checks it as a
	// stranger's: what reads strangers' bytes may be taken over.
	Learned []byte
}

func (h StreamHandoff) Close() {
	if h.Conn != nil {
		_ = h.Conn.Close()
	}
	if h.Target != nil {
		_ = h.Target.Close()
	}
}

// StreamListener is a stream transport's public listener behind a shared
// listener, bound to its StreamRouter.
type StreamListener interface {
	net.Listener
	// Camouflage is never nil. The caller sends there what it turns away before
	// routing.
	Camouflage() Camouflage
	// RouteStream reads the start of conn without terminating anything. Only
	// StreamRouted returns connections: anything else the listener turned away
	// itself, and the handoff carries at most the identity. serves is asked while
	// the connection is decided, so a link of a space that isn't served is turned
	// away like a stranger. waiting, if set, is called at most once, when conn needs
	// only its dialer's bytes and is held under the listener's own bounds: a caller
	// bounding the connections being routed lets go of this one there.
	RouteStream(conn net.Conn, serves func(Identity) bool, waiting func()) (StreamHandoff, StreamVerdict)
}

type Verdict uint8

const (
	Unknown Verdict = iota
	Routed
	// Stale is authenticated but sent outside the clock window or before the
	// router started, or by a sender a newer one replaced.
	Stale
	// Replayed is authenticated but delivered before.
	Replayed
)

// HandoffListener is a worker's listener for a stream transport behind a shared
// listener. ServeStream owns h's connections from then on, and must return at
// once: the worker hands it every connection in turn.
type HandoffListener interface {
	Listener
	ServeStream(h StreamHandoff)
}

// PacketRoutable is a datagram transport behind a shared listener: the gate has the
// public socket and forwards each Routed datagram untouched to its space's worker,
// whose replies go back out through that socket.
type PacketRoutable interface {
	Transport
	// PacketRouter follows peers' changes.
	PacketRouter(peers Peers) PacketRouter
	// ListenPacket checks cfg's settings as Listen would.
	ListenPacket(ctx context.Context, cfg ListenConfig) (*net.UDPConn, error)
	// ListenForwarded owns pc from then on.
	ListenForwarded(pc BatchConn, admission Admission) (Listener, error)
}

// StreamRoutable is a stream transport behind a shared listener: the gate
// accepts and routes connections, and passes each on to its space's worker's
// Handoff listener.
type StreamRoutable interface {
	Transport
	// StreamRouter follows peers' changes; the transport's listeners share it.
	StreamRouter(peers Peers) StreamRouter
	// Target is the address a listener with settings connects to for whoever comes: a
	// firewall opens nothing else to what listens.
	Target(settings []byte) (netip.AddrPort, error)
	// ListenStream checks settings as Listen would, and calls listen, which opens the
	// public socket, once they hold. A router of another transport is an error.
	ListenStream(ctx context.Context, settings []byte, listen func() (net.Listener, error), router StreamRouter) (StreamListener, error)
	// Handoff's address is where the public listener is bound, and settings its own.
	Handoff(address string, settings []byte, admission Admission) (HandoffListener, error)
}
