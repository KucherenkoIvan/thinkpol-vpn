//go:build !linux || android

package agent

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
)

func (n *Node) deviceOutlet(*host.Users) dataplane.Outlet { return nil }
