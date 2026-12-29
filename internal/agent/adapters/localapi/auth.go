package localapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"slices"
	"strconv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/KucherenkoIvan/go-kernel/grpckit"

	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

type Access uint8

const (
	AccessNone Access = iota
	// AccessControl leaves out the log's details and the diagnostics' parts that
	// name public addresses.
	AccessControl
	AccessAdmin
)

func (a Access) String() string {
	switch a {
	case AccessNone:
		return "none"
	case AccessControl:
		return "control"
	case AccessAdmin:
		return "admin"
	}
	return "Access(" + strconv.Itoa(int(a)) + ")"
}

// methodAccess is the level each call needs; a call not listed needs AccessAdmin.
var methodAccess = map[string]Access{
	localapiv1.LocalService_GetStatus_FullMethodName:            AccessControl,
	localapiv1.LocalService_WatchStatus_FullMethodName:          AccessControl,
	localapiv1.LocalService_ActivateSpace_FullMethodName:        AccessControl,
	localapiv1.LocalService_Connect_FullMethodName:              AccessControl,
	localapiv1.LocalService_Disconnect_FullMethodName:           AccessControl,
	localapiv1.LocalService_Refresh_FullMethodName:              AccessControl,
	localapiv1.LocalService_SetSplitTunnel_FullMethodName:       AccessControl,
	localapiv1.LocalService_SetConnectOnBoot_FullMethodName:     AccessControl,
	localapiv1.LocalService_SetKillSwitch_FullMethodName:        AccessControl,
	localapiv1.LocalService_SetAllowLocalNetwork_FullMethodName: AccessControl,
	localapiv1.LocalService_SetMode_FullMethodName:              AccessControl,
	localapiv1.LocalService_SetExit_FullMethodName:              AccessControl,
	localapiv1.LocalService_SetTransports_FullMethodName:        AccessControl,
	localapiv1.LocalService_SetAddressRules_FullMethodName:      AccessControl,
	localapiv1.LocalService_SetApps_FullMethodName:              AccessControl,
	localapiv1.LocalService_Quit_FullMethodName:                 AccessControl,
	localapiv1.LocalService_Leave_FullMethodName:                AccessControl,
	localapiv1.LocalService_Diagnose_FullMethodName:             AccessControl,
	localapiv1.LocalService_Join_FullMethodName:                 AccessControl,
	localapiv1.LocalService_WatchJoin_FullMethodName:            AccessControl,
	localapiv1.LocalService_StopJoin_FullMethodName:             AccessControl,
	localapiv1.LocalService_MakeKeys_FullMethodName:             AccessControl,
	localapiv1.LocalService_HandInFirstMap_FullMethodName:       AccessControl,
	localapiv1.LocalService_HandInMap_FullMethodName:            AccessControl,
	localapiv1.LocalService_WatchServers_FullMethodName:         AccessControl,
	localapiv1.LocalService_TailLogs_FullMethodName:             AccessControl,
}

// Caller is a client's credentials, as the OS recorded them when it connected.
type Caller struct {
	// Admin is root, or on Windows SYSTEM or an elevated administrator.
	Admin bool
	// User and Groups are a uid and gids in decimal, or SIDs. Groups are those
	// that grant something: the effective and the supplementary ones, or a
	// token's enabled ones.
	User   string
	Groups []string
}

func (Caller) AuthType() string { return "peer credentials" }

// Membership asks the OS's group database, which the caller's recorded groups can
// fall short of.
type Membership interface {
	IsMember(ctx context.Context, user, group string) (bool, error)
}

// Members are who is in a group now, users or other groups by their ids.
type Members interface {
	Members() ([]string, error)
}

// Policy: an administrator and the service's own user may do everything, the
// group's members may control the node, no one else may do anything.
type Policy struct {
	// Service matches no one on Windows, where the service's user may also be
	// an administrator's ordinary terminal.
	Service string
	// Group is empty when there is none.
	Group string
	// Membership, if set, is asked about a caller whose recorded groups lack
	// Group; an error means not a member.
	Membership Membership
	// Members, if set, are asked at each call and decide in place of the recorded
	// groups, which on Windows stay as they were when the caller signed in. An
	// error means not a member.
	Members Members
}

// NewPolicy takes a group's name or, but on Windows, its gid. With none, or one
// that doesn't exist, only administrators and the service's user may use the API.
func NewPolicy(group string) (Policy, error) {
	p := Policy{Service: strconv.Itoa(os.Geteuid())} // -1 on Windows, no one's SID
	if group == "" {
		return p, nil
	}
	id, err := findGroup(group)
	if err != nil {
		return Policy{}, fmt.Errorf("group %q: %w", group, err)
	}
	if id != "" {
		p.Group, p.Membership, p.Members = id, systemMembership(), systemMembers(group)
	}
	return p, nil
}

func (p Policy) isAdmin(c Caller) bool { return c.Admin || c.User == p.Service }

// access also returns why Membership couldn't say, if it failed: then c is not a
// member.
func (p Policy) access(ctx context.Context, c Caller) (Access, error) {
	switch {
	case p.isAdmin(c):
		return AccessAdmin, nil
	case p.Group == "":
		return AccessNone, nil
	case p.Members != nil:
		members, err := p.Members.Members()
		in := func(id string) bool { return slices.Contains(members, id) }
		if err != nil || !in(c.User) && !slices.ContainsFunc(c.Groups, in) {
			return AccessNone, err
		}
		return AccessControl, nil
	case slices.Contains(c.Groups, p.Group):
		return AccessControl, nil
	case p.Membership == nil:
		return AccessNone, nil
	}
	member, err := p.Membership.IsMember(ctx, c.User, p.Group)
	if err != nil || !member {
		return AccessNone, err
	}
	return AccessControl, nil
}

// allow logs a refusal without the caller's groups: only how many the kernel
// recorded.
func (p Policy) allow(ctx context.Context, log *slog.Logger, method string) error {
	need, ok := methodAccess[method]
	if !ok {
		need = AccessAdmin
	}
	c, ok := callerFrom(ctx)
	if !ok {
		log.Info("local API call refused: no peer credentials", "method", method, "refusal", PermissionDenied)
		return &Refusal{Code: PermissionDenied}
	}
	if need == AccessAdmin && !p.isAdmin(c) {
		return p.refuse(ctx, log, RootOnly, method, c, need)
	}
	got, err := p.access(ctx, c)
	if got >= need {
		return nil
	}
	if err != nil && ctx.Err() != nil {
		// Judged by ctx, not by err: a Directory Services timeout is a
		// DeadlineExceeded too, and that one is a failure to report.
		log.Debug("local API call abandoned during the membership lookup", "method", method, "uid", c.User)
		return ctx.Err()
	}
	if err != nil {
		code := MembershipCheckFailed
		if errors.Is(err, context.DeadlineExceeded) {
			code = MembershipUnknown
		}
		return p.refuse(ctx, log, code, method, c, need, "has", got.String(), "membership_err", err)
	}
	return p.refuse(ctx, log, PermissionDenied, method, c, need, "has", got.String())
}

func (p Policy) refuse(ctx context.Context, log *slog.Logger, code, method string, c Caller, need Access, extra ...any) error {
	attrs := []any{"method", method, "refusal", code, "uid", c.User, "needs", need.String(), "recorded_groups", len(c.Groups)}
	if p.Group != "" {
		attrs = append(attrs, "group", p.Group)
	}
	attrs = append(attrs, extra...)
	level := slog.LevelInfo
	if code == MembershipUnknown || code == MembershipCheckFailed {
		level = slog.LevelWarn
	}
	log.Log(ctx, level, "local API call refused", attrs...)
	return &Refusal{Code: code}
}

func callerFrom(ctx context.Context) (Caller, bool) {
	pr, ok := peer.FromContext(ctx)
	if !ok {
		return Caller{}, false
	}
	c, ok := pr.AuthInfo.(Caller)
	return c, ok
}

func (p Policy) serverOptions(log *slog.Logger) []grpckit.ServerOption {
	return []grpckit.ServerOption{
		grpckit.WithUnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			if err := p.allow(ctx, log, info.FullMethod); err != nil {
				return nil, err
			}
			return h(ctx, req)
		}),
		grpckit.WithStreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) error {
			if err := p.allow(ss.Context(), log, info.FullMethod); err != nil {
				return err
			}
			return h(srv, ss)
		}),
		grpckit.WithGRPCOptions(grpc.Creds(peerCredentials{})),
	}
}

// peerCredentials only read who connected: the connection stays a plain local
// socket or pipe.
type peerCredentials struct{}

func (peerCredentials) ServerHandshake(conn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	inner := conn
	if lc, ok := conn.(*limitedConn); ok {
		inner = lc.Conn
	}
	c, err := callerOf(inner)
	if err != nil {
		return nil, nil, fmt.Errorf("localapi: peer credentials: %w", err)
	}
	return conn, c, nil
}

func (peerCredentials) ClientHandshake(context.Context, string, net.Conn) (net.Conn, credentials.AuthInfo, error) {
	return nil, nil, errors.New("localapi: peer credentials are server-side only")
}

func (peerCredentials) Info() credentials.ProtocolInfo {
	return credentials.ProtocolInfo{SecurityProtocol: "peer credentials"}
}

func (c peerCredentials) Clone() credentials.TransportCredentials { return c }

//nolint:staticcheck // part of the interface, deprecated
func (peerCredentials) OverrideServerName(string) error { return nil }
