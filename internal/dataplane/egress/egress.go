package egress

import "errors"

type Uplink struct {
	// Name is the interface's name in the root namespace.
	Name string
	// IPv4 and IPv6 say which families reach the internet through it. For IPv6
	// it needs a global address too, which NAT66 masquerades to.
	IPv4, IPv6 bool
}

var ErrNoUplink = errors.New("egress: no default route")

var ErrUnsupported = errors.New("egress: needs Linux")
