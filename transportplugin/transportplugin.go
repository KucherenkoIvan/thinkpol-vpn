// Package transportplugin is the main function of a transport plugin written in Go.
//
// thinkpol is a VPN, and a transport is how the encrypted packets of a link between two of its
// machines get from one to the other. A plugin is a transport of your own: a program that thinkpol
// starts on both machines, hands packets on one and takes them from on the other. It may lose,
// delay and reorder them, as any network does, and can neither read nor forge them.
//
// To write one, implement TransportServiceServer of this module's package
// proto/gen/thinkpol/plugin/v1, whose comments are the contract, and give it to [Serve]. It has
// three methods: Describe says what the transport is, Link carries one link from its opening to
// its end, and Listen says who has connected. The package examples/transport-go of the same
// module is a whole plugin, over TCP, in 200 lines.
//
// Plugins run on Linux only. The command thinkpol plugin add installs one on a machine. In
// another language, serve the same contract without this package: it does no more than the
// handshake of github.com/hashicorp/go-plugin, a gRPC receive window of 64 KiB a call, which
// keeps a slow link's packets where thinkpol can still drop them, and the end that [Serve]
// describes.
//
// thinkpol makes several calls at a time, each on a goroutine of its own, so the implementation
// must be safe for that. An error that a method returns ends that call alone: the text gets into
// what thinkpol shows its user, and only the gRPC code Unauthenticated means something, as Link's
// comment says.
//
//archcheck:ports-only what a transport's own program imports
package transportplugin

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

// Handshake is what thinkpol and a plugin check about each other first. Its ProtocolVersion is
// the contract's: thinkpol runs no plugin of another one. A plugin needs only [Serve]. Don't
// change it.
var Handshake = plugin.HandshakeConfig{ProtocolVersion: 1, MagicCookieKey: "THINKPOL_TRANSPORT_PLUGIN", MagicCookieValue: "1"}

const (
	// endWithin is thinkpol's patience with a program it stops.
	endWithin = 2 * time.Second
	// window bounds the packets of one link that wait for a program that can't keep
	// up. gRPC's own grows to megabytes, which the link's traffic then waits behind.
	window = 64 << 10
)

// Serve answers thinkpol's calls with impl. Call it once, as the last thing in main: it doesn't
// return while thinkpol runs. When thinkpol stops the program, or ends itself, the calls'
// contexts end, and the program exits once the methods have returned, 2 seconds later at the
// latest. That is the time to tell the other machine.
//
// Standard input and standard output are thinkpol's, so write nothing to the latter. What the
// program writes to standard error gets into thinkpol's log. Started by hand, the program says
// that it is a plugin and exits with 1.
func Serve(impl pluginv1.TransportServiceServer) {
	serving := make(chan *grpc.Server, 1)
	go func() {
		// thinkpol holds the other end of standard input for as long as it lives.
		if os.Getenv(Handshake.MagicCookieKey) != "" {
			_, _ = io.Copy(io.Discard, os.Stdin)
			time.AfterFunc(endWithin, func() { os.Exit(0) })
			select {
			case s := <-serving:
				s.Stop()
			default:
			}
			os.Exit(0)
		}
	}()
	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: Handshake,
		Plugins:         plugin.PluginSet{"transport": &service{impl: impl}},
		GRPCServer: func(opts []grpc.ServerOption) *grpc.Server {
			s := grpc.NewServer(append(opts, grpc.WaitForHandlers(true), grpc.InitialWindowSize(window), grpc.InitialConnWindowSize(16*window))...)
			serving <- s
			return s
		},
		Logger: hclog.New(&hclog.LoggerOptions{Level: hclog.Error, Output: os.Stderr}),
	})
}

type service struct {
	plugin.NetRPCUnsupportedPlugin
	impl pluginv1.TransportServiceServer
}

func (s *service) GRPCServer(_ *plugin.GRPCBroker, g *grpc.Server) error {
	pluginv1.RegisterTransportServiceServer(g, s.impl)
	return nil
}

func (s *service) GRPCClient(context.Context, *plugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, nil
}
