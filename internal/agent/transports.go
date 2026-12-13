package agent

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

// TransportOptions are how the node's transports are built.
type TransportOptions struct {
	// MarkSockets marks the links' sockets past the route table (below).
	MarkSockets bool
	// ConnectTimeout bounds each TCP connect of a reality dial
	// (reality.Options.ConnectTimeout; the node's connect_timeout); zero
	// is the default.
	ConnectTimeout time.Duration
	// NotSentLowat and NotSentAuto bound a reality link's unsent bytes
	// (reality.Options; the node's notsent_lowat, NotSentLowat.Bound).
	NotSentLowat int
	NotSentAuto  bool
	// Options are config.json's options objects by transport name, each
	// passed to its transport's Configure, over the fields above; nil
	// without a config.json.
	Options map[string]json.RawMessage
	// Log gets what the transports report on their own
	// (reality.Options.Log).
	Log *slog.Logger
}

// Transports is the node's transport registry: every transport a map may
// name (udp, reality).
//
// With MarkSockets, every link's socket carries routetable.Mark on Linux
// and is bound to the physical interface on macOS
// (routetable.SocketControl), so it bypasses the TUN however the route
// table routes its destination: a device's links, where route-table
// mode sends everything else into the TUN. A server's workers don't mark
// (their namespaces route nothing into the TUN, and marking needs
// CAP_NET_ADMIN over the namespace). Never WireGuard: it has no sockets.
func Transports(o TransportOptions) (*transport.Registry, error) {
	var uo udp.Options
	ro := reality.Options{ConnectTimeout: o.ConnectTimeout, NotSentLowat: o.NotSentLowat, NotSentAuto: o.NotSentAuto, Log: o.Log}
	if o.MarkSockets {
		uo.Control = routetable.SocketControl()
		ro.Control = uo.Control
	}
	reg, err := transport.NewRegistry(udp.New(uo), reality.New(ro))
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(o.Options)) {
		t, ok := reg.Get(name)
		if !ok {
			return nil, fmt.Errorf("transport %s: options for a transport this build doesn't have", name)
		}
		if err := t.Configure(o.Options[name]); err != nil {
			return nil, fmt.Errorf("transport %s: %w", name, err)
		}
	}
	return reg, nil
}
