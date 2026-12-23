//go:build linux && !android

package agent

import "github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"

func Supported(Mode, routetable.RouteScope) error { return nil }
