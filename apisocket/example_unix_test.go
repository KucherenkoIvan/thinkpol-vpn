//go:build unix

package apisocket_test

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/KucherenkoIvan/thinkpol-vpn/apisocket"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// The example brings a stand-in for the service, so that it runs anywhere. With an installed
// one, socket is apisocket.Default().
func ExampleDial() {
	socket, stop := serve()
	defer stop()

	conn, err := grpc.NewClient("passthrough:///thinkpol",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return apisocket.Dial(ctx, socket)
		}),
		// The socket stays on this computer, so gRPC needs no TLS.
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	r, err := localapiv1.NewLocalServiceClient(conn).GetStatus(context.Background(), &localapiv1.GetStatusRequest{})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("the map's version is", r.GetStatus().GetMapVersion())
	// Output: the map's version is 7
}

type standIn struct {
	localapiv1.UnimplementedLocalServiceServer
}

func (standIn) GetStatus(context.Context, *localapiv1.GetStatusRequest) (*localapiv1.GetStatusResponse, error) {
	return &localapiv1.GetStatusResponse{Status: &localapiv1.Status{MapVersion: 7}}, nil
}

func serve() (socket string, stop func()) {
	dir, err := os.MkdirTemp("", "api")
	if err != nil {
		log.Fatal(err)
	}
	socket = filepath.Join(dir, "api.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		log.Fatal(err)
	}
	s := grpc.NewServer()
	localapiv1.RegisterLocalServiceServer(s, standIn{})
	go func() { _ = s.Serve(l) }()
	return socket, func() {
		s.Stop()
		_ = os.RemoveAll(dir)
	}
}
