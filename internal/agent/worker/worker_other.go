//go:build !linux || android

package worker

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func Run(context.Context, netmap.SpaceID, Serve) error { return ErrUnsupported }
