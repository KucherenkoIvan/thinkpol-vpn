// Package transportplugin serves a transport plugin written in Go. The contract is
// proto/thinkpol/plugin/v1/plugin.proto, the guide docs/writing-a-transport.md, and
// examples/transport-go a whole plugin.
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

// Handshake is what thinkpol and a plugin check about each other first. Its
// ProtocolVersion is the contract's.
var Handshake = plugin.HandshakeConfig{ProtocolVersion: 1, MagicCookieKey: "THINKPOL_TRANSPORT_PLUGIN", MagicCookieValue: "1"}

const (
	// endWithin is thinkpol's patience with a program it stops.
	endWithin = 2 * time.Second
	// window bounds the packets of one link that wait for a program that can't keep
	// up. gRPC's own grows to megabytes, which the link's traffic then waits behind.
	window = 64 << 10
)

// Serve is a plugin's main: it answers thinkpol's calls with impl until thinkpol
// ends. Then the calls' contexts end, and the program does once the calls returned,
// 2 seconds later at the latest: time to tell the other machine. Standard output is thinkpol's; what the program writes to standard error goes
// into thinkpol's log.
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
