package egress

import (
	"errors"
	"net/netip"
)

type Uplink struct {
	// Name is the interface's name in the root namespace.
	Name string
	// IPv4 and IPv6 say which families reach the internet through it. For IPv6
	// it needs a global address too, which NAT66 masquerades to.
	IPv4, IPv6 bool
}

// Interface is a named way out ([FindInterface]).
type Interface struct {
	Uplink
	// Addrs are the interface's own addresses, link-local ones left out.
	Addrs []netip.Addr
}

var ErrNoUplink = errors.New("egress: no default route")

var (
	// ErrInterfaceDown: the named interface is missing, down or without an
	// address.
	ErrInterfaceDown = errors.New("egress: the interface is missing or down")
	// ErrNeedsGateway: the named interface is a network, on which a default
	// route needs a gateway nobody named.
	ErrNeedsGateway = errors.New("egress: the interface is no point-to-point link")
)

var ErrUnsupported = errors.New("egress: needs Linux")
