package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ifbind"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

type TransportOptions struct {
	// Control is every socket's of the links; nil leaves them to the OS's routing.
	// Programs' transports dial by themselves.
	Control func(network, address string, c syscall.RawConn) error
	// Options are config.json's options objects by transport name. A name that
	// isn't the build's is a program's (program.Transport, not attached).
	Options map[string]json.RawMessage
	// Direct zero opens no direct way.
	Direct direct.Options
	Log    *slog.Logger
}

// physicalControl has a device's links leave by the physical network, around the TUN
// and another VPN. With no way there the socket doesn't open. The mark is what Linux's
// kill switch and routes know a link by.
func physicalControl(network, address string, c syscall.RawConn) error {
	if linksMarked {
		if err := routetable.SocketControl()(network, address, c); err != nil {
			return err
		}
	}
	return ifbind.Control(func(to netip.Addr) (ifbind.Interface, error) {
		r, index, err := netcfg.PhysicalRoute(to)
		return ifbind.Interface{Name: r.Interface, Index: index}, err
	})(network, address, c)
}

// Transports is the node's transport registry: every transport a map may name.
func Transports(o TransportOptions) (*transport.Registry, error) {
	if o.Direct.Listen == nil {
		o.Direct.Listen = func(context.Context) (*net.UDPConn, error) { return nil, errNoDirectWays }
	}
	all := []transport.Transport{udp.New(udp.Options{Control: o.Control}), reality.New(reality.Options{Control: o.Control, NotSentAuto: true, Log: o.Log}), direct.New(o.Direct)}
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
