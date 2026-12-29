package android

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
)

const (
	maxConnections = 1024
	maxSockets     = 512
	tcpBuffer      = 128 << 10
)

// newDirect opens what the rules send direct though Android has left it in the VPN: this process
// is outside, so its sockets leave by the phone's own network. It is one VPN's: its end closes
// everything, and nothing opens by an answer that was given for that VPN. It asks no app whether
// it's there still, which would wake the phone.
func newDirect(w sites.Ways, of *dns.Sites, out func(packet []byte)) (*sites.Direct, error) {
	return sites.NewDirect(w, of, ipstack.Options{
		MTU: MTU, Out: out, Buffer: tcpBuffer,
		Connections: ipstack.Bound{All: maxConnections, One: maxConnections},
		Sockets:     ipstack.Bound{All: maxSockets, One: maxSockets},
	})
}
