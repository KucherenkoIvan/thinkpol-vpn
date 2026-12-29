package localapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"slices"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/KucherenkoIvan/go-kernel/grpckit"

	"github.com/KucherenkoIvan/thinkpol-vpn/apisocket"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// Client is a local API client. What it returns is sanitized for a terminal, a [Refusal]
// too, whose words are for who shows it to find.
type Client struct {
	conn *grpc.ClientConn
	api  localapiv1.LocalServiceClient
	path string
}

// Dial tries the socket first, so that a missing service or a caller without
// access is told so plainly.
//
// On Unix the client doesn't authenticate the server: the socket's directory is the
// trust anchor. The checks in Listen (ownDir, checkParent) are all that keeps
// another process from posing as the service at the default path; they must stay
// exact. A path given by hand is trusted as given. On Windows apisocket checks the
// pipe's owner.
func Dial(path string) (*Client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	probe, err := apisocket.Dial(ctx, path)
	if err != nil {
		return nil, dialError(path, err)
	}
	_ = probe.Close()
	conn, err := grpckit.Connect("passthrough:///localhost", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return apisocket.Dial(ctx, path)
	}))
	if err != nil {
		return nil, err
	}
	return &Client{conn: conn, api: localapiv1.NewLocalServiceClient(conn), path: path}, nil
}

func (c *Client) Close() error { return c.conn.Close() }

func (c *Client) Status(ctx context.Context) (*localapiv1.Status, error) {
	resp, err := c.api.GetStatus(ctx, &localapiv1.GetStatusRequest{})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetStatus(), nil
}

// WatchStatus calls fn every interval (0: the service's default) until ctx ends
// (nil), fn fails, or the service stops.
func (c *Client) WatchStatus(ctx context.Context, interval time.Duration, fn func(*localapiv1.Status) error) error {
	req := &localapiv1.WatchStatusRequest{}
	if interval > 0 {
		req.Interval = durationpb.New(interval)
	}
	stream, err := c.api.WatchStatus(ctx, req)
	if err != nil {
		return c.explain(err)
	}
	for {
		resp, err := stream.Recv()
		if err != nil {
			return c.streamEnd(ctx, err)
		}
		if err := fn(sanitized(resp).GetStatus()); err != nil {
			return err
		}
	}
}

// Connect returns once the device is up.
func (c *Client) Connect(ctx context.Context) (*localapiv1.Status, error) {
	resp, err := c.api.Connect(ctx, &localapiv1.ConnectRequest{})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetStatus(), nil
}

// Disconnect returns once the device is down.
func (c *Client) Disconnect(ctx context.Context) (*localapiv1.Status, error) {
	resp, err := c.api.Disconnect(ctx, &localapiv1.DisconnectRequest{})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetStatus(), nil
}

// Refresh returns once each link has answered or failed, after 10 s at the latest.
func (c *Client) Refresh(ctx context.Context) (*localapiv1.Status, error) {
	resp, err := c.api.Refresh(ctx, &localapiv1.RefreshRequest{})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetStatus(), nil
}

// Quit returns once traffic goes direct and the service is about to end.
func (c *Client) Quit(ctx context.Context) error {
	_, err := c.api.Quit(ctx, &localapiv1.QuitRequest{})
	return c.explain(err)
}

// Leave returns once the machine isn't in that space, or with an empty id in none.
func (c *Client) Leave(ctx context.Context, space string) error {
	_, err := c.api.Leave(ctx, &localapiv1.LeaveRequest{SpaceId: space})
	return c.explain(err)
}

// ActivateSpace returns once what ran has ended; the service then goes on in that space.
func (c *Client) ActivateSpace(ctx context.Context, space string) error {
	_, err := c.api.ActivateSpace(ctx, &localapiv1.ActivateSpaceRequest{SpaceId: space})
	return c.explain(err)
}

func (c *Client) Join(ctx context.Context, r *localapiv1.JoinRequest) (*localapiv1.JoinProgress, error) {
	resp, err := c.api.Join(ctx, r)
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetProgress(), nil
}

// WatchJoin calls fn at once, then at every change, until a final state, ctx ends
// (nil), fn fails, or the service stops.
func (c *Client) WatchJoin(ctx context.Context, fn func(*localapiv1.JoinProgress) error) error {
	stream, err := c.api.WatchJoin(ctx, &localapiv1.WatchJoinRequest{})
	if err != nil {
		return c.explain(err)
	}
	for {
		resp, err := stream.Recv()
		if err != nil {
			return c.streamEnd(ctx, err)
		}
		if err := fn(sanitized(resp).GetProgress()); err != nil {
			return err
		}
	}
}

func (c *Client) StopJoin(ctx context.Context) error {
	_, err := c.api.StopJoin(ctx, &localapiv1.StopJoinRequest{})
	return c.explain(err)
}

func (c *Client) SetSplitTunnel(ctx context.Context, splitTunnel string) (*localapiv1.Status, error) {
	resp, err := c.api.SetSplitTunnel(ctx, &localapiv1.SetSplitTunnelRequest{SplitTunnel: splitTunnel})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetStatus(), nil
}

func (c *Client) SetExit(ctx context.Context, exit string) (*localapiv1.Status, error) {
	resp, err := c.api.SetExit(ctx, &localapiv1.SetExitRequest{Exit: exit})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetStatus(), nil
}

func (c *Client) SetTransports(ctx context.Context, nodeID string, choice *localapiv1.TransportChoice) (*localapiv1.Status, error) {
	resp, err := c.api.SetTransports(ctx, &localapiv1.SetTransportsRequest{NodeId: nodeID, Choice: choice})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetStatus(), nil
}

// DeviceStatus is refused (domain.ErrClosedOff) on a node that runs closed off.
func (c *Client) DeviceStatus(ctx context.Context) (*localapiv1.Status, error) {
	st, err := c.Status(ctx)
	if err != nil {
		return nil, err
	}
	if st.GetIsolation() != "" {
		return nil, &Refusal{Code: "closed_off"}
	}
	return st, nil
}

func (c *Client) SetConnectOnBoot(ctx context.Context, on bool) (*localapiv1.Status, error) {
	resp, err := c.api.SetConnectOnBoot(ctx, &localapiv1.SetConnectOnBootRequest{On: on})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetStatus(), nil
}

func (c *Client) SetKillSwitch(ctx context.Context, on bool) (*localapiv1.Status, error) {
	resp, err := c.api.SetKillSwitch(ctx, &localapiv1.SetKillSwitchRequest{On: on})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetStatus(), nil
}

func (c *Client) SetAllowLocalNetwork(ctx context.Context, on bool) (*localapiv1.Status, error) {
	resp, err := c.api.SetAllowLocalNetwork(ctx, &localapiv1.SetAllowLocalNetworkRequest{On: on})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetStatus(), nil
}

func (c *Client) SetMode(ctx context.Context, mode localapiv1.Mode) (*localapiv1.Status, error) {
	resp, err := c.api.SetMode(ctx, &localapiv1.SetModeRequest{Mode: mode})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetStatus(), nil
}

// AddressRules is refused as DeviceStatus is on a node that runs closed off.
func (c *Client) AddressRules(ctx context.Context) ([]*localapiv1.AddressRule, error) {
	st, err := c.DeviceStatus(ctx)
	return st.GetAddressRules(), err
}

func (c *Client) SetAddressRules(ctx context.Context, own []*localapiv1.AddressRule) (*localapiv1.Status, error) {
	resp, err := c.api.SetAddressRules(ctx, &localapiv1.SetAddressRulesRequest{Rules: own})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetStatus(), nil
}

// ChangeAddressRule gives what, a prefix or a site's name, another action, or none
// (unspecified). The rule goes before the first that holds its prefix, so that it
// decides; the service puts a site's in its place.
func ChangeAddressRule(own []*localapiv1.AddressRule, what string, a localapiv1.AddressAction) ([]*localapiv1.AddressRule, error) {
	p, err := parsePrefix(what)
	if err != nil {
		site, err := parseSite(what)
		if err != nil {
			return nil, &Refusal{Code: BadAddressRule}
		}
		own = slices.DeleteFunc(slices.Clone(own), func(r *localapiv1.AddressRule) bool { return r.GetName() == siteText(site) })
		if a != localapiv1.AddressAction_ADDRESS_ACTION_UNSPECIFIED {
			own = append(own, &localapiv1.AddressRule{Name: siteText(site), Action: a})
		}
		return own, nil
	}
	own = slices.DeleteFunc(slices.Clone(own), func(r *localapiv1.AddressRule) bool { return r.GetPrefix() == p.String() })
	if a == localapiv1.AddressAction_ADDRESS_ACTION_UNSPECIFIED {
		return own, nil
	}
	at := slices.IndexFunc(own, func(r *localapiv1.AddressRule) bool {
		o, err := parsePrefix(r.GetPrefix())
		return err == nil && o.Bits() <= p.Bits() && o.Contains(p.Addr())
	})
	if at < 0 {
		at = len(own)
	}
	return slices.Insert(own, at, &localapiv1.AddressRule{Prefix: p.String(), Action: a}), nil
}

// TailLogs calls fn with the last lines (0: the service's default), then, when
// following, with new ones, until ctx ends (nil), fn fails, or the service stops.
// missed counts lines the ring dropped before they could be sent.
func (c *Client) TailLogs(ctx context.Context, lines int, follow bool, fn func(lines []string, missed uint64) error) error {
	stream, err := c.api.TailLogs(ctx, &localapiv1.TailLogsRequest{Lines: uint32(min(uint64(max(lines, 0)), math.MaxUint32)), Follow: follow})
	if err != nil {
		return c.explain(err)
	}
	for {
		resp, err := stream.Recv()
		if err != nil {
			return c.streamEnd(ctx, err)
		}
		resp = sanitized(resp)
		if err := fn(resp.GetLines(), resp.GetMissed()); err != nil {
			return err
		}
	}
}

func (c *Client) streamEnd(ctx context.Context, err error) error {
	if errors.Is(err, io.EOF) || ctx.Err() != nil {
		return nil
	}
	return c.explain(err)
}

func dialError(path string, err error) error {
	socket := map[string]string{"socket": path}
	switch {
	case errors.Is(err, fs.ErrPermission):
		return &Refusal{Code: PermissionDenied, Details: socket}
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ECONNREFUSED):
		return &Refusal{Code: ServiceDown, Details: socket}
	}
	return fmt.Errorf("connecting to the local API at %s: %w", path, err)
}

func (c *Client) explain(err error) error {
	if r := RefusalIn(err); r.Code != "" {
		r.Code = agent.Sanitize(r.Code)
		for k, v := range r.Details {
			r.Details[k] = agent.Sanitize(v)
		}
		return r
	}
	st, ok := status.FromError(err)
	switch {
	case err == nil || !ok:
		return err
	case st.Code() == codes.Unavailable:
		// It answered Dial and is gone now.
		return &Refusal{Code: ServiceDown}
	case st.Code() == codes.DeadlineExceeded:
		return context.DeadlineExceeded // the service, which knows it too, may say so first
	}
	return fmt.Errorf("%s: %s", st.Code(), agent.Sanitize(st.Message()))
}
