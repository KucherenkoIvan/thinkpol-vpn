package localapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/user"
	"slices"
	"strconv"
	"syscall"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/KucherenkoIvan/go-kernel/grpckit"

	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

type Access uint8

const (
	AccessNone Access = iota
	// AccessControl leaves out the agent's log and the diagnostics' parts that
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
	localapiv1.LocalService_GetStatus_FullMethodName:        AccessControl,
	localapiv1.LocalService_WatchStatus_FullMethodName:      AccessControl,
	localapiv1.LocalService_ListSpaces_FullMethodName:       AccessControl,
	localapiv1.LocalService_Connect_FullMethodName:          AccessControl,
	localapiv1.LocalService_Disconnect_FullMethodName:       AccessControl,
	localapiv1.LocalService_SetRulePreset_FullMethodName:    AccessControl,
	localapiv1.LocalService_SetConnectOnBoot_FullMethodName: AccessControl,
	localapiv1.LocalService_SetKillSwitch_FullMethodName:    AccessControl,
	localapiv1.LocalService_SetAllowLAN_FullMethodName:      AccessControl,
	localapiv1.LocalService_Diagnose_FullMethodName:         AccessControl,
	localapiv1.LocalService_TailLogs_FullMethodName:         AccessAdmin,
}

// Caller is a client's credentials, as the kernel recorded them when it connected.
type Caller struct {
	UID uint32
	// GIDs are its effective group and its supplementary groups.
	GIDs []uint32
}

func (Caller) AuthType() string { return "peer credentials" }

// Membership asks the OS's group database, which the caller's recorded groups can
// fall short of.
type Membership interface {
	IsMember(ctx context.Context, uid, gid uint32) (bool, error)
}

// Policy: root and the service's own user may do everything, the group's members
// may control the node, no one else may do anything.
type Policy struct {
	ServiceUID uint32
	Group      uint32
	HasGroup   bool
	// Membership, if set, is asked about a caller whose recorded groups lack
	// Group; an error means not a member.
	Membership Membership
}

// NewPolicy takes a group's name or gid. With none, or one that doesn't exist,
// only root and the service's user may use the API.
func NewPolicy(group string) (Policy, error) {
	p, err := policyFor(group)
	if err != nil {
		return Policy{}, err
	}
	if p.HasGroup {
		p.Membership = systemMembership()
	}
	return p, nil
}

func policyFor(group string) (Policy, error) {
	p := Policy{ServiceUID: uint32(os.Geteuid())}
	if group == "" {
		return p, nil
	}
	if gid, err := strconv.ParseUint(group, 10, 32); err == nil {
		p.Group, p.HasGroup = uint32(gid), true
		return p, nil
	}
	g, err := user.LookupGroup(group)
	if errors.As(err, new(user.UnknownGroupError)) {
		// The pure-Go lookup reads /etc/group only; macOS keeps its
		// groups in Directory Services.
		if gid, ok := systemGroup(group); ok {
			p.Group, p.HasGroup = gid, true
		}
		return p, nil
	}
	if err != nil {
		return Policy{}, fmt.Errorf("group %q: %w", group, err)
	}
	gid, err := strconv.ParseUint(g.Gid, 10, 32)
	if err != nil {
		return Policy{}, fmt.Errorf("group %q: gid %q: %w", group, g.Gid, err)
	}
	p.Group, p.HasGroup = uint32(gid), true
	return p, nil
}

func (p Policy) isAdmin(c Caller) bool { return c.UID == 0 || c.UID == p.ServiceUID }

// access also returns why Membership couldn't say, if it failed: then c is not a
// member.
func (p Policy) access(ctx context.Context, c Caller) (Access, error) {
	switch {
	case p.isAdmin(c):
		return AccessAdmin, nil
	case !p.HasGroup:
		return AccessNone, nil
	case slices.Contains(c.GIDs, p.Group):
		return AccessControl, nil
	case p.Membership == nil:
		return AccessNone, nil
	}
	member, err := p.Membership.IsMember(ctx, c.UID, p.Group)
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
		log.Info("local API call refused: no peer credentials", "method", method, "refusal", ErrPermissionDenied.code)
		return ErrPermissionDenied
	}
	if need == AccessAdmin && !p.isAdmin(c) {
		p.logRefusal(ctx, log, ErrRootOnly, method, c, need)
		return ErrRootOnly
	}
	got, err := p.access(ctx, c)
	if got >= need {
		return nil
	}
	if err != nil && ctx.Err() != nil {
		// Judged by ctx, not by err: a Directory Services timeout is a
		// DeadlineExceeded too, and that one is a failure to report.
		log.Debug("local API call abandoned during the membership lookup", "method", method, "uid", c.UID)
		return ctx.Err()
	}
	if err != nil {
		refusal := ErrMembershipCheckFailed
		if errors.Is(err, context.DeadlineExceeded) {
			refusal = ErrMembershipUnknown
		}
		p.logRefusal(ctx, log, refusal, method, c, need, "has", got.String(), "membership_err", err)
		return refusal
	}
	p.logRefusal(ctx, log, ErrPermissionDenied, method, c, need, "has", got.String())
	return ErrPermissionDenied
}

func (p Policy) logRefusal(ctx context.Context, log *slog.Logger, refusal Error, method string, c Caller, need Access, extra ...any) {
	attrs := []any{"method", method, "refusal", refusal.code, "uid", c.UID, "needs", need.String(), "recorded_groups", len(c.GIDs)}
	if p.HasGroup {
		attrs = append(attrs, "group", p.Group)
	}
	attrs = append(attrs, extra...)
	level := slog.LevelInfo
	if refusal == ErrMembershipUnknown || refusal == ErrMembershipCheckFailed {
		level = slog.LevelWarn
	}
	log.Log(ctx, level, "local API call refused", attrs...)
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
// socket.
type peerCredentials struct{}

func (peerCredentials) ServerHandshake(conn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	uc, ok := conn.(syscall.Conn)
	if _, unix := conn.LocalAddr().(*net.UnixAddr); !ok || !unix {
		return nil, nil, errors.New("localapi: not a Unix socket connection")
	}
	c, err := callerOf(uc)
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
