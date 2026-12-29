package localapi

import (
	"context"
	"log/slog"
	"math"
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/KucherenkoIvan/go-kernel/app"
	"github.com/KucherenkoIvan/go-kernel/grpckit"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/logring"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

type Options struct {
	// Socket is an absolute path, in a directory of its own, or a pipe's.
	Socket string
	// Group's members may control the node; empty, or a group that doesn't
	// exist, leaves the API to administrators.
	Group string
	// Device has no Member on a machine that is in no space, and refuses there.
	Device *usecases.DeviceCommands
	Join   *usecases.JoinCommands
	Spaces *usecases.SpaceCommands
	// SetKillSwitch is for a machine in no space too.
	SetKillSwitch func(ctx context.Context, on bool) error
	// Quit returns once the node or the joining has ended, which stops this API.
	Quit         func(ctx context.Context) error
	Status       func() agent.Status
	Diagnose     func(ctx context.Context, withHostParts bool) agent.Diagnostics
	HandInMap    func(envelope []byte) (version uint64, err error)
	WatchServers func(ctx context.Context, servers []netmap.NodeID, now bool, got func(netmap.NodeID, blobs.ServerNews) error) error
	Logs         *logring.Ring
	Log          *slog.Logger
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
	for grpcCode, refusals := range grpcCodes {
		for _, code := range refusals {
			opts = append(opts, grpckit.WithErrorCode(code, grpcCode))
		}
	}
	srv := grpckit.NewServer(opts...)
	localapiv1.RegisterLocalServiceServer(srv, &server{o: o, policy: p, shutdown: shutdown.Done()})
	return srv
}

type server struct {
	localapiv1.UnimplementedLocalServiceServer
	o        Options
	policy   Policy
	shutdown <-chan struct{}

	// The status watchers share: taken at most once per
	// minWatchInterval, however many watch.
	mu       sync.Mutex
	shared   *localapiv1.Status
	sharedAt time.Time
}

func (s *server) status() *localapiv1.Status { return statusProto(s.o.Status(), s.o.Version) }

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
	if err := s.o.Device.Connect(ctx); err != nil {
		return nil, err
	}
	return &localapiv1.ConnectResponse{Status: s.status()}, nil
}

func (s *server) Disconnect(ctx context.Context, _ *localapiv1.DisconnectRequest) (*localapiv1.DisconnectResponse, error) {
	if err := s.o.Device.Disconnect(ctx); err != nil {
		return nil, err
	}
	return &localapiv1.DisconnectResponse{Status: s.status()}, nil
}

func (s *server) Refresh(ctx context.Context, _ *localapiv1.RefreshRequest) (*localapiv1.RefreshResponse, error) {
	if err := s.o.Device.Refresh(ctx); err != nil {
		return nil, err
	}
	return &localapiv1.RefreshResponse{Status: s.status()}, nil
}

func (s *server) Quit(ctx context.Context, _ *localapiv1.QuitRequest) (*localapiv1.QuitResponse, error) {
	if err := s.o.Quit(ctx); err != nil {
		return nil, err
	}
	return &localapiv1.QuitResponse{}, nil
}

func (s *server) Leave(ctx context.Context, req *localapiv1.LeaveRequest) (*localapiv1.LeaveResponse, error) {
	var err error
	if id, _ := netmap.ParseSpaceID(req.GetSpaceId()); req.GetSpaceId() == "" {
		err = s.o.Spaces.LeaveActive(ctx)
	} else {
		err = s.o.Spaces.Leave(ctx, id) // the zero one is no space's
	}
	if err != nil {
		return nil, err
	}
	return &localapiv1.LeaveResponse{}, nil
}

func (s *server) ActivateSpace(ctx context.Context, req *localapiv1.ActivateSpaceRequest) (*localapiv1.ActivateSpaceResponse, error) {
	id, _ := netmap.ParseSpaceID(req.GetSpaceId()) // the zero one is no space's
	if err := s.o.Spaces.Activate(ctx, id); err != nil {
		return nil, err
	}
	return &localapiv1.ActivateSpaceResponse{}, nil
}

func (s *server) Join(ctx context.Context, req *localapiv1.JoinRequest) (*localapiv1.JoinResponse, error) {
	p, err := s.o.Join.Join(ctx, domain.JoinRequest{Link: req.GetLink(), Name: req.GetName(), LAN: req.GetLan(), Tunnel: req.GetTunnel(), KillSwitch: req.GetKillSwitch(),
		ConnectOnBoot: req.ConnectOnBoot, AllowLocalNetwork: req.AllowLocalNetwork})
	if err != nil {
		return nil, err
	}
	return &localapiv1.JoinResponse{Progress: joinProgressProto(p)}, nil
}

func (s *server) WatchJoin(_ *localapiv1.WatchJoinRequest, stream grpc.ServerStreamingServer[localapiv1.WatchJoinResponse]) error {
	stopping := false
	for {
		p, changed, err := s.o.Join.JoinProgress()
		if err != nil {
			return err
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
	if err := s.o.Join.StopJoin(); err != nil {
		return nil, err
	}
	return &localapiv1.StopJoinResponse{}, nil
}

func (s *server) MakeKeys(context.Context, *localapiv1.MakeKeysRequest) (*localapiv1.MakeKeysResponse, error) {
	r, err := s.o.Join.MakeKeys()
	if err != nil {
		return nil, err
	}
	return &localapiv1.MakeKeysResponse{NodePublic: keyfile.NodeKeys{ID: r.Node, Map: r.Map, WireGuard: r.WireGuard}.PublicText()}, nil
}

func (s *server) HandInFirstMap(ctx context.Context, req *localapiv1.HandInFirstMapRequest) (*localapiv1.HandInFirstMapResponse, error) {
	// One that doesn't parse trusts nobody, and no map opens with it.
	trust, _ := keyfile.ParseTrust("", req.GetSpacePublic())
	version, err := s.o.Join.HandInFirstMap(ctx, trust, req.GetMap())
	if err != nil {
		return nil, err
	}
	return &localapiv1.HandInFirstMapResponse{Version: version}, nil
}

func (s *server) SetSplitTunnel(ctx context.Context, req *localapiv1.SetSplitTunnelRequest) (*localapiv1.SetSplitTunnelResponse, error) {
	if err := s.o.Device.SetSplitTunnel(ctx, req.GetSplitTunnel()); err != nil {
		return nil, err
	}
	return &localapiv1.SetSplitTunnelResponse{Status: s.status()}, nil
}

func (s *server) SetExit(ctx context.Context, req *localapiv1.SetExitRequest) (*localapiv1.SetExitResponse, error) {
	if err := s.o.Device.SetExit(ctx, req.GetExit()); err != nil {
		return nil, err
	}
	return &localapiv1.SetExitResponse{Status: s.status()}, nil
}

func (s *server) SetTransports(ctx context.Context, req *localapiv1.SetTransportsRequest) (*localapiv1.SetTransportsResponse, error) {
	// An id that doesn't parse is the zero one, no node's.
	entry, _ := netmap.ParseNodeID(req.GetNodeId())
	choice := domain.TransportChoice{Off: req.GetChoice().GetOff(), Order: req.GetChoice().GetOrder()}
	if err := s.o.Device.SetTransports(ctx, entry, choice); err != nil {
		return nil, err
	}
	return &localapiv1.SetTransportsResponse{Status: s.status()}, nil
}

func (s *server) SetConnectOnBoot(_ context.Context, req *localapiv1.SetConnectOnBootRequest) (*localapiv1.SetConnectOnBootResponse, error) {
	if err := s.o.Device.SetConnectOnBoot(req.GetOn()); err != nil {
		return nil, err
	}
	return &localapiv1.SetConnectOnBootResponse{Status: s.status()}, nil
}

func (s *server) SetKillSwitch(ctx context.Context, req *localapiv1.SetKillSwitchRequest) (*localapiv1.SetKillSwitchResponse, error) {
	if err := s.o.SetKillSwitch(ctx, req.GetOn()); err != nil {
		return nil, err
	}
	return &localapiv1.SetKillSwitchResponse{Status: s.status()}, nil
}

func (s *server) SetAllowLocalNetwork(ctx context.Context, req *localapiv1.SetAllowLocalNetworkRequest) (*localapiv1.SetAllowLocalNetworkResponse, error) {
	if err := s.o.Device.SetAllowLocalNetwork(ctx, req.GetOn()); err != nil {
		return nil, err
	}
	return &localapiv1.SetAllowLocalNetworkResponse{Status: s.status()}, nil
}

func (s *server) SetMode(ctx context.Context, req *localapiv1.SetModeRequest) (*localapiv1.SetModeResponse, error) {
	var mode domain.Mode // none, which is refused
	switch req.GetMode() {
	case localapiv1.Mode_MODE_TUNNEL:
		mode = domain.ModeTunnel
	case localapiv1.Mode_MODE_LAN:
		mode = domain.ModeLAN
	}
	if err := s.o.Device.SetMode(ctx, mode); err != nil {
		return nil, err
	}
	return &localapiv1.SetModeResponse{Status: s.status()}, nil
}

func (s *server) SetAddressRules(ctx context.Context, req *localapiv1.SetAddressRulesRequest) (*localapiv1.SetAddressRulesResponse, error) {
	own, err := addressRules(req.GetRules())
	if err != nil {
		return nil, err
	}
	if err := s.o.Device.SetAddressRules(ctx, own); err != nil {
		return nil, err
	}
	return &localapiv1.SetAddressRulesResponse{Status: s.status()}, nil
}

func (s *server) SetApps(ctx context.Context, req *localapiv1.SetAppsRequest) (*localapiv1.SetAppsResponse, error) {
	if err := s.o.Device.SetApps(ctx, req.GetApps()); err != nil {
		return nil, err
	}
	return &localapiv1.SetAppsResponse{Status: s.status()}, nil
}

func (s *server) HandInMap(_ context.Context, req *localapiv1.HandInMapRequest) (*localapiv1.HandInMapResponse, error) {
	version, err := s.o.HandInMap(req.GetMap())
	if err != nil {
		return nil, err
	}
	return &localapiv1.HandInMapResponse{Version: version}, nil
}

func (s *server) WatchServers(req *localapiv1.WatchServersRequest, stream grpc.ServerStreamingServer[localapiv1.WatchServersResponse]) error {
	var servers []netmap.NodeID
	for _, text := range req.GetServers() {
		id, _ := netmap.ParseNodeID(text) // as in SetTransports
		servers = append(servers, id)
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
	err := s.o.WatchServers(ctx, servers, req.GetNow(), func(id netmap.NodeID, news blobs.ServerNews) error {
		resp := &localapiv1.WatchServersResponse{Server: id.String(), MapVersion: news.MapVersion, Records: news.Records, Now: news.Now}
		for place, sealed := range news.Waiting {
			resp.Waiting = append(resp.Waiting, &localapiv1.WaitingJoinRequest{Place: place.String(), Sealed: sealed[:]})
		}
		return stream.Send(resp)
	})
	if ctx.Err() != nil {
		return stream.Context().Err()
	}
	return err
}

func (s *server) TailLogs(req *localapiv1.TailLogsRequest, stream grpc.ServerStreamingServer[localapiv1.TailLogsResponse]) error {
	// Through uint64, so the count stays positive where int is 32 bits.
	n := int(min(uint64(req.GetLines()), math.MaxInt32))
	if n == 0 {
		n = 100
	}
	c, ok := callerFrom(stream.Context())
	whole := ok && s.policy.isAdmin(c)
	lines, next, _ := s.o.Logs.Since(0)
	if !whole {
		lines = memberLines(lines)
	}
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
		lines, next, missed = s.o.Logs.Since(next)
		if !whole {
			lines = memberLines(lines)
		}
		if len(lines) == 0 && missed == 0 {
			continue
		}
		if err := stream.Send(&localapiv1.TailLogsResponse{Lines: lines, Missed: missed}); err != nil {
			return err
		}
	}
}
