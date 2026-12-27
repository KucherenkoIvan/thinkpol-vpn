package localapi

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/KucherenkoIvan/go-kernel/app"
	"github.com/KucherenkoIvan/go-kernel/grpckit"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/logring"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

type Node interface {
	Status() agent.Status
	Connect(ctx context.Context) error
	Disconnect(ctx context.Context) error
	SetSplitTunnel(ctx context.Context, splitTunnel string) error
	SetExit(ctx context.Context, exit string) error
	SetTransports(ctx context.Context, entry netmap.NodeID, choice agent.TransportChoice) error
	SetConnectOnBoot(on bool) error
	SetKillSwitch(ctx context.Context, on bool) error
	SetAllowLocalNetwork(ctx context.Context, on bool) error
	SetMode(ctx context.Context, mode domain.Mode) error
	SetAddressRules(ctx context.Context, own []netmap.Rule) error
	Diagnose(ctx context.Context, host bool) agent.Diagnostics
	Join(r agent.JoinRequest) (agent.JoinProgress, error)
	JoinProgress() (p agent.JoinProgress, changed <-chan struct{}, err error)
	StopJoin() error
	MakeKeys() (publicFile []byte, err error)
	HandInFirstMap(trustFile, envelope []byte) (version uint64, err error)
	HandInMap(envelope []byte) (uint64, error)
	WatchServers(ctx context.Context, servers []netmap.NodeID, got func(netmap.NodeID, blobs.ServerNews) error) error
	// Quit returns once the node has ended, which stops this API.
	Quit(ctx context.Context) error
}

type Options struct {
	// Socket is an absolute path, in a directory of its own, or a pipe's.
	Socket string
	// Group's members may control the node; empty, or a group that doesn't
	// exist, leaves the API to administrators.
	Group string
	Node  Node
	Logs  *logring.Ring
	Log   *slog.Logger
	// RetryAfter is how long to wait before serving again after the API
	// failed; 0 is DefaultRetryAfter.
	RetryAfter time.Duration
	Version    string
}

const DefaultRetryAfter = 10 * time.Second

// Adapter serves the local API until ctx ends. The API failing never stops the
// node: the VPN keeps running without it, and the API is tried again.
func Adapter(o Options) app.Adapter {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.RetryAfter == 0 {
		o.RetryAfter = DefaultRetryAfter
	}
	return app.Adapter{Name: "local API", Run: func(ctx context.Context) error {
		for {
			err := serveOnce(ctx, o)
			if ctx.Err() != nil {
				return nil
			}
			o.Log.Error("the local API is down: the node runs on without it; retrying", "socket", o.Socket, "in", o.RetryAfter, "err", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(o.RetryAfter):
			}
		}
	}}
}

func serveOnce(ctx context.Context, o Options) error {
	p, err := NewPolicy(o.Group)
	if err != nil {
		return err
	}
	if o.Group != "" && p.Group == "" {
		o.Log.Warn("no such group: the local API is the administrator's only", "group", o.Group)
	}
	l, err := Listen(o.Socket, p)
	if err != nil {
		return err
	}
	o.Log.Info("local API listening", "socket", o.Socket)
	return grpckit.Serve(ctx, NewGRPCServer(ctx, o, p), l)
}

// MaxStreams bounds the calls in flight on one connection.
const MaxStreams = 16

// NewGRPCServer ends streams when shutdown does, so a stop doesn't wait out their
// grace period.
func NewGRPCServer(shutdown context.Context, o Options, p Policy) *grpc.Server {
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	opts := append([]grpckit.ServerOption(nil), p.serverOptions(log)...)
	opts = append(opts, grpckit.WithGRPCOptions(grpc.MaxConcurrentStreams(MaxStreams), grpc.MaxRecvMsgSize(netmap.MaxEnvelopeSize+1<<10)))
	if o.Log != nil {
		opts = append(opts, grpckit.WithLogger(o.Log))
	}
	for _, r := range refusals {
		opts = append(opts, grpckit.WithErrorCode(r.err.code, r.code))
	}
	srv := grpckit.NewServer(opts...)
	localapiv1.RegisterLocalServiceServer(srv, &server{node: o.Node, logs: o.Logs, version: o.Version, policy: p, shutdown: shutdown.Done()})
	return srv
}

type server struct {
	localapiv1.UnimplementedLocalServiceServer
	node     Node
	logs     *logring.Ring
	version  string
	policy   Policy
	shutdown <-chan struct{}

	// The status watchers share: taken at most once per
	// minWatchInterval, however many watch.
	mu       sync.Mutex
	shared   *localapiv1.Status
	sharedAt time.Time
}

func (s *server) status() *localapiv1.Status { return statusProto(s.node.Status(), s.version) }

// sharedStatus's message is shared: nobody may change it.
func (s *server) sharedStatus() *localapiv1.Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shared == nil || time.Since(s.sharedAt) >= minWatchInterval {
		s.shared, s.sharedAt = s.status(), time.Now()
	}
	return s.shared
}

const (
	minWatchInterval     = 250 * time.Millisecond
	defaultWatchInterval = time.Second
)

const logsPoll = 200 * time.Millisecond

func (s *server) GetStatus(context.Context, *localapiv1.GetStatusRequest) (*localapiv1.GetStatusResponse, error) {
	return &localapiv1.GetStatusResponse{Status: s.status()}, nil
}

func (s *server) WatchStatus(req *localapiv1.WatchStatusRequest, stream grpc.ServerStreamingServer[localapiv1.WatchStatusResponse]) error {
	every := defaultWatchInterval
	if req.GetInterval() != nil {
		every = max(req.GetInterval().AsDuration(), minWatchInterval)
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if err := stream.Send(&localapiv1.WatchStatusResponse{Status: s.sharedStatus()}); err != nil {
			return err
		}
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case <-s.shutdown:
			return nil
		case <-tick.C:
		}
	}
}

func (s *server) Connect(ctx context.Context, _ *localapiv1.ConnectRequest) (*localapiv1.ConnectResponse, error) {
	if err := s.node.Connect(ctx); err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.ConnectResponse{Status: s.status()}, nil
}

func (s *server) Disconnect(ctx context.Context, _ *localapiv1.DisconnectRequest) (*localapiv1.DisconnectResponse, error) {
	if err := s.node.Disconnect(ctx); err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.DisconnectResponse{Status: s.status()}, nil
}

func (s *server) Quit(ctx context.Context, _ *localapiv1.QuitRequest) (*localapiv1.QuitResponse, error) {
	if err := s.node.Quit(ctx); err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.QuitResponse{}, nil
}

// nodeErrors are the node's errors that say nothing more than their code.
var nodeErrors = []struct {
	node error
	code Error
}{
	{domain.ErrClosedOff, ErrClosedOff},
	{agent.ErrNoSpace, ErrNoSpace},
	{agent.ErrAlreadyInSpace, ErrAlreadyInSpace},
	{domain.ErrNotJoining, ErrNotJoining},
	{join.ErrLink, ErrBadLink},
	{join.ErrNothingAsked, ErrNothingAsked},
	{agent.ErrBadJoinName, ErrBadName},
	{agent.ErrConfigDiffers, ErrConfigDiffers},
	{agent.ErrNoExit, ErrNoExit},
	{ports.ErrNotRunning, ErrNotRunning},
	{domain.ErrUnknownSplitTunnel, ErrUnknownSplitTunnel},
	{agent.ErrUnknownExit, ErrUnknownExit},
	{agent.ErrUnknownTransport, ErrUnknownTransport},
	{agent.ErrFallbackOnly, ErrFallbackOnly},
	{agent.ErrSplitTunnelNotEnforced, ErrSplitTunnelNotEnforced},
	{agent.ErrSplitTunnelIncomplete, ErrSplitTunnelIncomplete},
	{rules.ErrSplitTunnelUnavailable, ErrSplitTunnelUnavailable},
	{agent.ErrMapRefused, ErrMapRefused},
	{netmap.ErrNotNewer, ErrMapNotNewer},
	{agent.ErrUnknownNode, ErrUnknownNode},
}

// nodeError tells a failed start only by its step: the detail went to the node's
// log.
func nodeError(err error) error {
	for _, e := range nodeErrors {
		if errors.Is(err, e.node) {
			return e.code
		}
	}
	var se *agent.StartError
	var ne *agent.KillSwitchNotEnforcedError
	var left *agent.HostNotRestoredError
	switch {
	case errors.Is(err, agent.ErrDNSUnprotected):
		return dnsUnprotected(dns.Causes(err))
	case errors.As(err, &se):
		return startFailed(se.Step)
	case errors.As(err, &ne):
		return killSwitchNotEnforced(ne.Reason)
	case errors.As(err, &left):
		return ErrHostNotRestored.withDetail(strings.Join(left.Left, ", "))
	}
	return err
}

func (s *server) ListSpaces(context.Context, *localapiv1.ListSpacesRequest) (*localapiv1.ListSpacesResponse, error) {
	st := s.node.Status()
	if st.NoSpace {
		return &localapiv1.ListSpacesResponse{}, nil
	}
	return &localapiv1.ListSpacesResponse{Spaces: []*localapiv1.Space{{Id: st.Space.String(), Active: true}}}, nil
}

func (s *server) Join(_ context.Context, req *localapiv1.JoinRequest) (*localapiv1.JoinResponse, error) {
	p, err := s.node.Join(agent.JoinRequest{Link: req.GetLink(), Name: req.GetName(), LAN: req.GetLan(), Tunnel: req.GetTunnel(), KillSwitch: req.GetKillSwitch()})
	if err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.JoinResponse{Progress: joinProgressProto(p)}, nil
}

func (s *server) WatchJoin(_ *localapiv1.WatchJoinRequest, stream grpc.ServerStreamingServer[localapiv1.WatchJoinResponse]) error {
	stopping := false
	for {
		p, changed, err := s.node.JoinProgress()
		if err != nil {
			return nodeError(err)
		}
		if err := stream.Send(&localapiv1.WatchJoinResponse{Progress: joinProgressProto(p)}); err != nil || stopping || p.State.Final() {
			return err
		}
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case <-changed:
		case <-s.shutdown:
			// The machine that has just joined stops this API: its last state
			// is sent all the same.
			stopping = true
		}
	}
}

func (s *server) StopJoin(context.Context, *localapiv1.StopJoinRequest) (*localapiv1.StopJoinResponse, error) {
	if err := s.node.StopJoin(); err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.StopJoinResponse{}, nil
}

func (s *server) MakeKeys(context.Context, *localapiv1.MakeKeysRequest) (*localapiv1.MakeKeysResponse, error) {
	public, err := s.node.MakeKeys()
	if err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.MakeKeysResponse{NodePublic: public}, nil
}

func (s *server) HandInFirstMap(_ context.Context, req *localapiv1.HandInFirstMapRequest) (*localapiv1.HandInFirstMapResponse, error) {
	version, err := s.node.HandInFirstMap(req.GetSpacePublic(), req.GetMap())
	if err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.HandInFirstMapResponse{Version: version}, nil
}

func (s *server) SetSplitTunnel(ctx context.Context, req *localapiv1.SetSplitTunnelRequest) (*localapiv1.SetSplitTunnelResponse, error) {
	if err := s.node.SetSplitTunnel(ctx, req.GetSplitTunnel()); err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.SetSplitTunnelResponse{Status: s.status()}, nil
}

func (s *server) SetExit(ctx context.Context, req *localapiv1.SetExitRequest) (*localapiv1.SetExitResponse, error) {
	if err := s.node.SetExit(ctx, req.GetExit()); err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.SetExitResponse{Status: s.status()}, nil
}

func (s *server) SetTransports(ctx context.Context, req *localapiv1.SetTransportsRequest) (*localapiv1.SetTransportsResponse, error) {
	// An id that doesn't parse is the zero one, no node's.
	entry, _ := netmap.ParseNodeID(req.GetNodeId())
	choice := agent.TransportChoice{Off: req.GetChoice().GetOff(), Order: req.GetChoice().GetOrder()}
	if err := s.node.SetTransports(ctx, entry, choice); err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.SetTransportsResponse{Status: s.status()}, nil
}

func (s *server) SetConnectOnBoot(_ context.Context, req *localapiv1.SetConnectOnBootRequest) (*localapiv1.SetConnectOnBootResponse, error) {
	if err := s.node.SetConnectOnBoot(req.GetOn()); err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.SetConnectOnBootResponse{Status: s.status()}, nil
}

func (s *server) SetKillSwitch(ctx context.Context, req *localapiv1.SetKillSwitchRequest) (*localapiv1.SetKillSwitchResponse, error) {
	if err := s.node.SetKillSwitch(ctx, req.GetOn()); err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.SetKillSwitchResponse{Status: s.status()}, nil
}

func (s *server) SetAllowLocalNetwork(ctx context.Context, req *localapiv1.SetAllowLocalNetworkRequest) (*localapiv1.SetAllowLocalNetworkResponse, error) {
	if err := s.node.SetAllowLocalNetwork(ctx, req.GetOn()); err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.SetAllowLocalNetworkResponse{Status: s.status()}, nil
}

func (s *server) SetMode(ctx context.Context, req *localapiv1.SetModeRequest) (*localapiv1.SetModeResponse, error) {
	mode := domain.ModeTunnel
	switch req.GetMode() {
	case localapiv1.Mode_MODE_TUNNEL:
	case localapiv1.Mode_MODE_LAN:
		mode = domain.ModeLAN
	default:
		return nil, ErrUnknownMode
	}
	if err := s.node.SetMode(ctx, mode); err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.SetModeResponse{Status: s.status()}, nil
}

func (s *server) SetAddressRules(ctx context.Context, req *localapiv1.SetAddressRulesRequest) (*localapiv1.SetAddressRulesResponse, error) {
	own, err := addressRules(req.GetRules())
	if err != nil {
		return nil, err
	}
	if err := s.node.SetAddressRules(ctx, own); err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.SetAddressRulesResponse{Status: s.status()}, nil
}

func (s *server) HandInMap(_ context.Context, req *localapiv1.HandInMapRequest) (*localapiv1.HandInMapResponse, error) {
	version, err := s.node.HandInMap(req.GetMap())
	if err != nil {
		return nil, nodeError(err)
	}
	return &localapiv1.HandInMapResponse{Version: version}, nil
}

func (s *server) WatchServers(req *localapiv1.WatchServersRequest, stream grpc.ServerStreamingServer[localapiv1.WatchServersResponse]) error {
	var servers []netmap.NodeID
	for _, text := range req.GetServers() {
		id, err := netmap.ParseNodeID(text)
		if err != nil {
			return ErrUnknownNode
		}
		servers = append(servers, id)
	}
	if len(servers) == 0 {
		return ErrUnknownNode
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	go func() {
		select {
		case <-s.shutdown:
			cancel()
		case <-ctx.Done():
		}
	}()
	err := s.node.WatchServers(ctx, servers, func(id netmap.NodeID, news blobs.ServerNews) error {
		resp := &localapiv1.WatchServersResponse{Server: id.String(), MapVersion: news.MapVersion}
		for place, sealed := range news.Waiting {
			resp.Waiting = append(resp.Waiting, &localapiv1.WaitingJoinRequest{Place: place.String(), Sealed: sealed[:]})
		}
		return stream.Send(resp)
	})
	if ctx.Err() != nil {
		return stream.Context().Err()
	}
	return nodeError(err)
}

func (s *server) TailLogs(req *localapiv1.TailLogsRequest, stream grpc.ServerStreamingServer[localapiv1.TailLogsResponse]) error {
	// Through uint64, so the count stays positive where int is 32 bits.
	n := int(min(uint64(req.GetLines()), math.MaxInt32))
	if n == 0 {
		n = 100
	}
	lines, next, _ := s.logs.Since(0)
	lines = lines[len(lines)-min(n, len(lines)):]
	if err := stream.Send(&localapiv1.TailLogsResponse{Lines: lines}); err != nil {
		return err
	}
	if !req.GetFollow() {
		return nil
	}
	tick := time.NewTicker(logsPoll)
	defer tick.Stop()
	for {
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case <-s.shutdown:
			return nil
		case <-tick.C:
		}
		var missed uint64
		lines, next, missed = s.logs.Since(next)
		if len(lines) == 0 && missed == 0 {
			continue
		}
		if err := stream.Send(&localapiv1.TailLogsResponse{Lines: lines, Missed: missed}); err != nil {
			return err
		}
	}
}
