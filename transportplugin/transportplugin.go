// Package transportplugin serves a transport plugin written in Go. The contract is
// proto/thinkpol/plugin/v1/plugin.proto, the guide docs/writing-a-transport.md, and
// examples/transport-go a whole plugin.
package transportplugin

import (
	"context"
	"io"
	"os"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

// Handshake is what thinkpol and a plugin check about each other first. Its
// ProtocolVersion is the contract's.
var Handshake = plugin.HandshakeConfig{ProtocolVersion: 1, MagicCookieKey: "THINKPOL_TRANSPORT_PLUGIN", MagicCookieValue: "1"}

// Serve is a plugin's main: it answers thinkpol's calls with impl until thinkpol
// ends. Standard output is thinkpol's; what the program writes to standard error goes
// into thinkpol's log.
func Serve(impl pluginv1.TransportServiceServer) {
	go func() {
		// thinkpol holds the other end of standard input for as long as it lives.
		if os.Getenv(Handshake.MagicCookieKey) != "" {
			_, _ = io.Copy(io.Discard, os.Stdin)
			os.Exit(0)
		}
	}()
	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: Handshake,
		Plugins:         plugin.PluginSet{"transport": &service{impl: impl}},
		GRPCServer:      plugin.DefaultGRPCServer,
		Logger:          hclog.New(&hclog.LoggerOptions{Level: hclog.Error, Output: os.Stderr}),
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
