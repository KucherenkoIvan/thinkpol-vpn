package program

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

const (
	// AnswerWithin is the longest a working program takes to answer anything that
	// doesn't wait for the network.
	AnswerWithin = 5 * time.Second
	// maxMessage bounds what one message of a program's makes core allocate.
	maxMessage = 256 << 10
	// streamWindow bounds what a program can send of a link nobody reads.
	streamWindow = 1 << 20
	// maxPackets of maxFrame bytes stay under the 4 MiB gRPC takes by default.
	maxPackets = 64
	// linkHeaders are IPv6's and UDP's, which core takes off a datagram
	// transport's link MTU.
	linkHeaders = 40 + 8
)

var errNotRunning = errors.New("the program isn't running")

// Transport carries links over a program that Attach connects it to.
type Transport struct {
	name string

	mu      sync.Mutex
	options json.RawMessage
	conn    *grpc.ClientConn // nil while no program runs
	why     error            // of conn's absence
	about   *pluginv1.DescribeResponse
}

var _ transport.Transport = (*Transport)(nil)

func New(name string) *Transport {
	return &Transport{name: name, why: errNotRunning, about: &pluginv1.DescribeResponse{}}
}

// Attach has new links go over c, a connection to the program, which it owns.
func (t *Transport) Attach(ctx context.Context, c net.Conn) error {
	conn, about, err := connect(ctx, c)
	if err != nil {
		return err
	}
	t.replace(conn, about, nil)
	return nil
}

// Detach closes every link. Dials say why until the next Attach.
func (t *Transport) Detach(why error) { t.replace(nil, nil, why) }

func (t *Transport) replace(conn *grpc.ClientConn, about *pluginv1.DescribeResponse, why error) {
	t.mu.Lock()
	old := t.conn
	t.conn, t.why = conn, why
	if about != nil {
		t.about = about
	}
	t.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
}

// connect owns c.
func connect(ctx context.Context, c net.Conn) (*grpc.ClientConn, *pluginv1.DescribeResponse, error) {
	once := make(chan net.Conn, 1)
	once <- c
	conn, err := grpc.NewClient("passthrough:///"+c.RemoteAddr().String(),
		append(dialOptions(), grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
				select {
				case c := <-once:
					return c, nil
				default:
					return nil, errNotRunning
				}
			}))...)
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	about, err := describe(ctx, conn)
	if err != nil {
		_ = conn.Close()
		select {
		case c := <-once:
			_ = c.Close()
		default:
		}
		return nil, nil, err
	}
	return conn, about, nil
}

func dialOptions() []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxMessage), grpc.MaxCallSendMsgSize(2*maxPackets*transport.MaxPacketSize)),
		grpc.WithInitialWindowSize(streamWindow), grpc.WithInitialConnWindowSize(4 * streamWindow),
		grpc.WithIdleTimeout(0), // the connection can't be made again
		grpc.WithDisableServiceConfig(),
	}
}

func describe(ctx context.Context, conn *grpc.ClientConn) (*pluginv1.DescribeResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, AnswerWithin)
	defer cancel()
	about, err := pluginv1.NewTransportServiceClient(conn).Describe(ctx, &pluginv1.DescribeRequest{})
	if err != nil {
		return nil, fmt.Errorf("it doesn't describe itself: %w", said(err))
	}
	return about, nil
}

// said is what the program ended a call with, without gRPC's words; nil if it had
// nothing to say.
func said(err error) error {
	s, ok := status.FromError(err)
	switch {
	case errors.Is(err, io.EOF):
		return nil
	case !ok || s.Message() == "":
		return err
	}
	return errors.New(s.Message())
}

func (t *Transport) client() (pluginv1.TransportServiceClient, string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.conn == nil {
		return nil, "", fmt.Errorf("transport %s: %w", t.name, t.why)
	}
	return pluginv1.NewTransportServiceClient(t.conn), string(t.options), nil
}

func (t *Transport) described() *pluginv1.DescribeResponse {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.about
}

func (t *Transport) Name() string { return t.name }

// Configure takes any object: the program judges it when it opens a link.
func (t *Transport) Configure(options json.RawMessage) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.options = options
	return nil
}

func (t *Transport) Dialer() transport.Dialer { return t }

// Network is of a datagram transport where the program has a largest packet: core
// then keeps packets within DefaultLinkMTU.
func (t *Transport) Network() string {
	if t.described().GetMaxPacketBytes() > 0 {
		return "udp"
	}
	return "tcp"
}

func (t *Transport) DefaultLinkMTU() int {
	return int(min(t.described().GetMaxPacketBytes(), transport.MaxPacketSize)) + linkHeaders
}

func (t *Transport) Overhead(transport.Shaping) int { return 0 }

func (t *Transport) DefaultTiming() transport.Timing {
	about := t.described()
	d := transport.Timing{
		WakeupLimit:  min(time.Duration(about.GetWakeupLimitSeconds())*time.Second, transport.MaxWakeupLimit),
		IdleCheckMin: 5 * time.Second, IdleCheckMax: 14 * time.Second,
	}
	if c := about.GetIdleCheck(); c != nil {
		within := func(seconds uint32, least time.Duration) time.Duration {
			return min(max(time.Duration(seconds)*time.Second, least), transport.MaxIdleCheck)
		}
		d.IdleCheckMin = within(c.GetMinSeconds(), transport.MinIdleCheck)
		d.IdleCheckMax = within(c.GetMaxSeconds(), d.IdleCheckMin)
	}
	return d
}

// The contract has no shaping: a program shapes its traffic as its settings say.
func checkShaping(s transport.Shaping) error { return transport.ShapingSupport{}.Check(s) }

// CheckEndpoint leaves the address and the settings to the program's own answer.
func (t *Transport) CheckEndpoint(_ string, cfg transport.DialConfig) error {
	return checkShaping(cfg.Shaping)
}

func (t *Transport) CheckInbound(pl transport.PeerLink) error {
	if len(pl.Verifier) == 0 {
		return errors.New("no credential")
	}
	return checkShaping(pl.Shaping)
}

func (t *Transport) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	if err := t.CheckEndpoint(endpoint, cfg); err != nil {
		return nil, err
	}
	client, options, err := t.client()
	if err != nil {
		return nil, err
	}
	l, err := t.open(ctx, client, endpoint, &pluginv1.LinkRequest{Link: &pluginv1.LinkRequest_Dial{Dial: &pluginv1.Dial{
		Address: endpoint, Credential: cfg.Credential, Settings: cfg.Settings, OptionsJson: options,
	}}})
	if err != nil {
		return nil, fmt.Errorf("transport %s: %w", t.name, err)
	}
	return l, nil
}

type addr struct{ name, address string }

func (a addr) Network() string { return a.name }

func (a addr) String() string {
	if a.address == "" {
		return a.name
	}
	return a.address
}
