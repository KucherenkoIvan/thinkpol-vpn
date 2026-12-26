package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

type TransportOptions struct {
	MarkSockets bool
	// Options are config.json's options objects by transport name.
	Options map[string]json.RawMessage
	Log     *slog.Logger
}

// Transports is the node's transport registry: every transport a map may name.
//
// MarkSockets makes every link's socket bypass the TUN however the route table
// routes its destination: routetable.Mark on Linux, bound to the physical
// interface on macOS and Windows. A server's workers don't mark: their namespaces route
// nothing into the TUN, and marking needs CAP_NET_ADMIN over the namespace.
func Transports(o TransportOptions) (*transport.Registry, error) {
	var uo udp.Options
	ro := reality.Options{NotSentAuto: true, Log: o.Log}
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
			return nil, &TransportConfigError{Name: name, Err: errors.New("no such transport in this build")}
		}
		if err := t.Configure(o.Options[name]); err != nil {
			return nil, &TransportConfigError{Name: name, Err: err}
		}
	}
	return reg, nil
}

// transportNames are the build's transports, sorted.
func transportNames() []string { return buildTransports().Names() }

func buildTransports() *transport.Registry {
	reg, err := Transports(TransportOptions{})
	if err != nil {
		panic(err) // two of the build's transports share a name
	}
	return reg
}

// TransportConfigError is a transport's refusal of its options, or options for a
// transport the build doesn't have.
type TransportConfigError struct {
	Name string
	Err  error
}

func (e *TransportConfigError) Error() string { return fmt.Sprintf("transport %s: %v", e.Name, e.Err) }
func (e *TransportConfigError) Unwrap() error { return e.Err }
