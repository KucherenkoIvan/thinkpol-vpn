package localapi

import (
	"errors"

	"github.com/KucherenkoIvan/go-kernel/grpckit"
	"google.golang.org/grpc/codes"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// Refusal is an expected no, by its code: the domain's, or one of these.
type Refusal = grpckit.RemoteDomainError

const (
	PermissionDenied = "permission_denied"
	// RootOnly: the caller's groups aren't asked, none grants the call.
	RootOnly = "root_only"
	// MembershipUnknown: the OS didn't say in time whether the caller is in the group;
	// trying again may pass.
	MembershipUnknown = "membership_unknown"
	// MembershipCheckFailed: asking the OS failed otherwise; trying again won't help until
	// the OS is fixed.
	MembershipCheckFailed = "membership_check_failed"
	BadAddressRule        = "bad_address_rule"

	// The client finds these; none is ever sent.

	// ServiceDown: nothing listens at the socket.
	ServiceDown = "service_down"
	// ServiceNotAnswering: something accepted diag's connection but didn't answer in time.
	ServiceNotAnswering = "service_not_answering"
	// ServiceRestarted: an agent answered once diag had read the host without one.
	ServiceRestarted = "service_restarted_during_read"
)

// RefusalIn is the refusal that err is or wraps, one without a code if it is none.
func RefusalIn(err error) *Refusal {
	r := &Refusal{}
	_ = errors.As(err, &r)
	return r
}

// grpcCodes: any other goes as FailedPrecondition.
var grpcCodes = map[codes.Code][]string{
	codes.PermissionDenied: {PermissionDenied, RootOnly},
	codes.Unavailable:      {MembershipUnknown, domain.ErrNotRunning.Error()},
	codes.Internal:         {MembershipCheckFailed},
	codes.InvalidArgument: {
		BadAddressRule, domain.ErrUnknownSplitTunnel.Error(), domain.ErrUnknownMode.Error(), domain.ErrUnknownExit.Error(), domain.ErrBadApp.Error(),
		domain.ErrUnknownNode.Error(), domain.ErrUnknownTransport.Error(), domain.ErrUnknownSpace.Error(),
		domain.ErrBadLink.Error(), domain.ErrNothingAsked.Error(), domain.ErrBadJoinName.Error(),
	},
}
