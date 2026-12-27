package localapi

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/KucherenkoIvan/go-kernel/ddd"
	"google.golang.org/grpc/codes"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
)

// Error is an expected refusal, sent to clients by its code. Every Error is one of
// [refusals], or one of them with a detail; a test fails on one built anywhere
// else in the package.
type Error struct {
	ddd.DomainError
	code string
}

func (e Error) Error() string { return e.code }

func (e Error) Code() string { return e.code }

// withDetail puts detail in the code (`start_failed:tun`): the interceptor sends
// the code alone, so the detail can't go beside it.
func (e Error) withDetail(detail string) Error { return Error{code: e.code + ":" + detail} }

func (e Error) detail(code string) (string, bool) {
	if detail, ok := strings.CutPrefix(code, e.code+":"); ok {
		return detail, true
	}
	return "", false
}

var (
	ErrPermissionDenied = Error{code: "permission_denied"}
	// ErrRootOnly: the caller's groups aren't asked, none grants the call.
	ErrRootOnly = Error{code: "root_only"}
	// ErrMembershipUnknown: the OS didn't say in time whether the caller is
	// in the group; trying again may pass.
	ErrMembershipUnknown = Error{code: "membership_unknown"}
	// ErrMembershipCheckFailed: asking the OS failed otherwise; trying again
	// won't help until the OS is fixed.
	ErrMembershipCheckFailed = Error{code: "membership_check_failed"}
	ErrClosedOff             = Error{code: "closed_off"}
	// ErrNotRunning: the service answers, but its node isn't running.
	ErrNotRunning             = Error{code: "not_running"}
	ErrSplitTunnelUnavailable = Error{code: "split_tunnel_unavailable"}
	// ErrSplitTunnelNotEnforced: the choice is stored, but the router keeps the one
	// it had until a retry lays it out.
	ErrSplitTunnelNotEnforced = Error{code: "split_tunnel_not_enforced"}
	// ErrSplitTunnelIncomplete: the router enforces the choice, but laying out the
	// rest of it failed; retried.
	ErrSplitTunnelIncomplete = Error{code: "split_tunnel_incomplete"}
	ErrUnknownSplitTunnel    = Error{code: "unknown_split_tunnel"}
	// ErrDNSUnprotected: the device is up, but its OS may resolve names outside
	// the node. Its detail is the causes, if any.
	ErrDNSUnprotected = Error{code: "dns_not_protected"}
	// ErrStartFailed's detail is only the step: the failure itself stays in the
	// service's log.
	ErrStartFailed = Error{code: "start_failed"}
	// ErrKillSwitchNotEnforced: the toggle is stored, but the kill switch isn't
	// as meant. Its detail is the reason (agent.KillSwitchError).
	ErrKillSwitchNotEnforced = Error{code: "kill_switch_not_enforced"}
	ErrUnknownMode           = Error{code: "unknown_mode"}
	// ErrNoExit: refused with nothing stored.
	ErrNoExit         = Error{code: "no_exit"}
	ErrBadAddressRule = Error{code: "bad_address_rule"}
	// ErrHostNotRestored: a Quit left something of the node on the host. Its detail
	// is what (agent.HostNotRestoredError).
	ErrHostNotRestored = Error{code: "host_not_restored"}
	// ErrNoSpace: a control that needs a space, on a machine that is in none.
	ErrNoSpace        = Error{code: "no_space"}
	ErrAlreadyInSpace = Error{code: "already_in_space"}
	ErrNotJoining     = Error{code: "not_joining"}
	ErrBadLink        = Error{code: "bad_link"}
	ErrNothingAsked   = Error{code: "nothing_asked"}
	ErrBadName        = Error{code: "bad_name"}
	// ErrConfigDiffers: the node owner's config.json is never changed by a join.
	ErrConfigDiffers = Error{code: "config_differs"}
	// ErrMapRefused: not the space's, or damaged.
	ErrMapRefused = Error{code: "map_refused"}
	// ErrMapNotNewer: an older map than the node's, or another of its version.
	ErrMapNotNewer = Error{code: "map_not_newer"}
	ErrUnknownNode = Error{code: "unknown_node"}
	// ErrFallbackOnly: the space keeps the transport for when the others fail.
	ErrFallbackOnly     = Error{code: "fallback_only"}
	ErrUnknownExit      = Error{code: "unknown_exit"}
	ErrUnknownTransport = Error{code: "unknown_transport"}
	// ErrServiceDown: nothing listens at the socket. Found by the client, never
	// sent.
	ErrServiceDown = Error{code: "service_down"}
	// ErrServiceNotAnswering: something accepted diag's connection but didn't
	// answer in time. Found by the client, never sent.
	ErrServiceNotAnswering = Error{code: "service_not_answering"}
	// ErrServiceRestarted: an agent answered once diag had read the host
	// without one. Found by the client, never sent.
	ErrServiceRestarted = Error{code: "service_restarted_during_read"}
)

// refusals: msg is what a client tells a person, a detail filling the %s of a
// detailed one. A detailed refusal's code varies, so it goes as grpckit's default,
// FailedPrecondition.
// The lab checks how messages begin: both permission refusals with "permission
// denied", service_down's with "the thinkpol service". The rest may change.
var refusals = []struct {
	err      Error
	code     codes.Code
	msg      string
	detailed bool
}{
	{ErrPermissionDenied, codes.PermissionDenied, "permission denied: the local API is for " + superuser + " and the members of its group", false},
	{ErrRootOnly, codes.PermissionDenied, "permission denied: only " + superuser + " may do that; the members of the local API's group get the status and the controls", false},
	{ErrMembershipUnknown, codes.Unavailable, "the service couldn't find out from the OS whether you're in the local API's group: try again", false},
	{ErrMembershipCheckFailed, codes.Internal, "the service couldn't ask the OS whether you're in the local API's group: the OS's directory service failed, and trying again won't help until it is fixed", false},
	{ErrClosedOff, codes.FailedPrecondition, "this node runs closed off (isolation in config.json): it serves its spaces whenever it runs", false},
	{ErrNotRunning, codes.Unavailable, "the node is not running", false},
	{ErrSplitTunnelUnavailable, codes.FailedPrecondition, "this space can't build that split tunnel (no chain, or no domestic list): it is kept, and enforced failing closed", false},
	{ErrSplitTunnelNotEnforced, codes.FailedPrecondition, "the choice is stored, but laying it out failed before the router took it: the router keeps the split tunnel it had until a retry succeeds (see the status)", false},
	{ErrSplitTunnelIncomplete, codes.FailedPrecondition, "the choice is stored and in place, but laying out the rest of it (an exit node's device or the OS routing table) failed: retrying (see the status)", false},
	{ErrUnknownSplitTunnel, codes.InvalidArgument, "no such split tunnel: space, off or domestic-direct", false},
	{ErrDNSUnprotected, codes.FailedPrecondition, "connected, but DNS is not protected: the system may resolve names outside the tunnel; the tunnel stays up", false},
	{ErrStartFailed, codes.FailedPrecondition, "starting the data plane failed at step %q", true},
	{ErrKillSwitchNotEnforced, codes.FailedPrecondition, "the setting is kept, but the kill switch is not enforced: %s", true},
	{ErrUnknownMode, codes.InvalidArgument, "no such mode: tunnel or lan", false},
	{ErrNoExit, codes.FailedPrecondition, "this space gives this device no way out to the internet, so its mode can't be tunnel", false},
	{ErrBadAddressRule, codes.InvalidArgument, fmt.Sprintf("not a rule for addresses: want an address or a prefix like 192.0.2.0/24 (IPv4 as IPv4), and direct, tunnel or block; at most %d", rules.MaxLocalRules), false},
	{ErrHostNotRestored, codes.FailedPrecondition, "some of what the service changed on this machine couldn't be put back (%s), so it runs on, disconnected: try again", true},
	{ErrNoSpace, codes.FailedPrecondition, "this machine isn't in a space yet: `thinkpol join <join link>` joins one", false},
	{ErrAlreadyInSpace, codes.FailedPrecondition, "this machine is already in a space. To leave it: `thinkpol service uninstall`, delete " +
		filepath.Join(agent.DefaultDataDir, agent.SpaceDir) + ", then install thinkpol again as the first time", false},
	{ErrNotJoining, codes.FailedPrecondition, "this machine isn't joining a space: `thinkpol join <join link>` starts it", false},
	{ErrBadLink, codes.InvalidArgument, "this isn't a whole join link: copy it again, from thinkpol:// to its end", false},
	{ErrNothingAsked, codes.InvalidArgument, "-lan and -tunnel are both off: leave at least one on", false},
	{ErrBadName, codes.InvalidArgument, "a name has 1 to 63 lowercase letters, digits and dashes, and starts and ends with a letter or digit", false},
	{ErrConfigDiffers, codes.FailedPrecondition, "this machine's config.json doesn't fit: the join link's transport must be in it. Change or remove " + agent.DefaultConfigPath + ", then restart the service", false},
	{ErrMapRefused, codes.FailedPrecondition, "not a map this node can use: another space's, or damaged", false},
	{ErrMapNotNewer, codes.FailedPrecondition, "the node has a newer map, or another one with the same version", false},
	{ErrUnknownNode, codes.InvalidArgument, "no such node in this node's map", false},
	{ErrFallbackOnly, codes.FailedPrecondition, "the space keeps this transport for when the others fail", false},
	{ErrUnknownExit, codes.InvalidArgument, "the space offers this device no such exit", false},
	{ErrUnknownTransport, codes.InvalidArgument, "the space has no such transport to this node", false},
	{ErrServiceDown, codes.Unavailable, "the thinkpol service is not running", false},
	{ErrServiceNotAnswering, codes.Unavailable, "the thinkpol service is not answering", false},
	{ErrServiceRestarted, codes.Unavailable, "the thinkpol service came up while diag read the host", false},
}

// Refusals are every refusal a client may find in an error with errors.Is.
func Refusals() []Error {
	out := make([]Error, 0, len(refusals))
	for _, r := range refusals {
		out = append(out, r.err)
	}
	return out
}

// refusalMsg puts a detail the message has no place for after it, in parentheses.
func refusalMsg(e Error, detail string) string {
	for _, r := range refusals {
		if r.err == e {
			switch {
			case r.detailed:
				return fmt.Sprintf(r.msg, agent.Sanitize(detail))
			case detail != "":
				return r.msg + " (" + agent.Sanitize(detail) + ")"
			}
			return r.msg
		}
	}
	return e.code
}

// IsPermission reports a refusal by who the caller is, not a failure to find out.
func IsPermission(err error) bool {
	return errors.Is(err, ErrPermissionDenied) || errors.Is(err, ErrRootOnly)
}

func startFailed(step dataplane.Step) Error { return ErrStartFailed.withDetail(string(step)) }

// dnsUnprotected sanitizes the causes: they hold names the OS was given.
func dnsUnprotected(causes []string) Error {
	if len(causes) == 0 {
		return ErrDNSUnprotected
	}
	clean := make([]string, len(causes))
	for i, c := range causes {
		clean[i] = agent.Sanitize(c)
	}
	return ErrDNSUnprotected.withDetail(strings.Join(clean, "; "))
}

func killSwitchNotEnforced(reason agent.KillSwitchError) Error {
	return ErrKillSwitchNotEnforced.withDetail(string(reason))
}
