//go:build !linux || android

package agent

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const gateRuns = false

func (n *Node) deviceInbound(reg *transport.Registry, _ *host.Users) engine.Inbound {
	return withIngress{engine.DirectInbound(reg)}
}
