package agent

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

type TransportOptions struct {
	// RoutesAll, asked at every dial, is whether the TUN takes everything, and not the
	// other nodes' addresses alone. nil leaves the links to the OS's routing: a
	// worker's namespace routes nothing into the TUN.
	RoutesAll func() bool
	// Options are config.json's options objects by transport name. A name that
	// isn't the build's is a program's (program.Transport, not attached).
	Options map[string]json.RawMessage
	// P2P nil is one that opens no way.
	P2P *p2p.Transport
	Log *slog.Logger
}

// Transports is the node's transport registry: every transport a map may name.
// Programs' transports dial by themselves.
func Transports(o TransportOptions) (*transport.Registry, error) {
	if o.P2P == nil {
		o.P2P = p2p.New(p2p.Options{})
	}
	var control func(network, address string, c syscall.RawConn) error
	if o.RoutesAll != nil {
		control = host.LinkControl(o.RoutesAll)
	}
	all := []transport.Transport{udp.New(udp.Options{Control: control}), reality.New(reality.Options{Control: control, NotSentAuto: true, Log: o.Log}), o.P2P}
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
