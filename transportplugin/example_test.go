package transportplugin_test

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
	"github.com/KucherenkoIvan/thinkpol-vpn/transportplugin"
)

// carrier is a plugin's frame. The methods it doesn't have yet answer Unimplemented.
type carrier struct {
	pluginv1.UnimplementedTransportServiceServer
}

func (carrier) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: "carrier", Version: "1", MaxPacketBytes: 1200}, nil
}

func (carrier) Link(stream pluginv1.TransportService_LinkServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	if first.GetDial() == nil {
		return status.Error(codes.Unimplemented, "this one only dials")
	}
	// Connect to the address in the Dial, say so with an empty message, then pass packets
	// both ways until either end is done.
	if err := stream.Send(&pluginv1.LinkResponse{}); err != nil {
		return err
	}
	for {
		m, err := stream.Recv()
		if err != nil {
			return err
		}
		_ = m.GetPackets() // send them to the other machine
	}
}

// This is a plugin's whole main. Only thinkpol can start the program, so the example isn't run.
func ExampleServe() {
	transportplugin.Serve(carrier{})
}
