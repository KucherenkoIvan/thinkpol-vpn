package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type TransportOptions struct {
	// MarkSockets is asked at every dial; nil: never.
	MarkSockets func() bool
	// Options are config.json's options objects by transport name. A name that
	// isn't the build's is a program's (program.Transport, not attached).
	Options map[string]json.RawMessage
	// Direct nil is one that opens no way.
	Direct *direct.Transport
	Log    *slog.Logger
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
	if control := routetable.SocketControl(); control != nil && o.MarkSockets != nil {
		uo.Control = func(network, address string, c syscall.RawConn) error {
			if !o.MarkSockets() {
				return nil
			}
			return control(network, address, c)
		}
		ro.Control = uo.Control
	}
	if o.Direct == nil {
		o.Direct = newDirectWays(netmap.WireGuardPrivateKey{}, nil, direct.Options{Listen: func(context.Context, uint16) (transport.BatchConn, error) {
			return nil, errNoDirectWays
		}}).transport
	}
	all := []transport.Transport{udp.New(uo), reality.New(ro), o.Direct}
	names := slices.Sorted(maps.Keys(o.Options))
	for _, name := range names {
		if !slices.ContainsFunc(all, func(t transport.Transport) bool { return t.Name() == name }) {
			all = append(all, program.New(name))
		}
	}
	reg, err := transport.NewRegistry(all...)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		t, _ := reg.Get(name)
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

// TransportConfigError is a transport's refusal of its options.
type TransportConfigError struct {
	Name string
	Err  error
}

func (e *TransportConfigError) Error() string { return fmt.Sprintf("transport %s: %v", e.Name, e.Err) }
func (e *TransportConfigError) Unwrap() error { return e.Err }
