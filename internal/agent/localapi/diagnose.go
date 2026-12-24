package localapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/KucherenkoIvan/go-kernel/grpckit"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// Diagnose leaves out the host's parts, which name public addresses, for the group.
func (s *server) Diagnose(ctx context.Context, _ *localapiv1.DiagnoseRequest) (*localapiv1.DiagnoseResponse, error) {
	c, ok := callerFrom(ctx)
	d := s.node.Diagnose(ctx, ok && s.policy.isAdmin(c))
	d.Agent = agent.AgentRunning
	return &localapiv1.DiagnoseResponse{Diagnostics: diagnosticsProto(d, time.Now(), s.version)}, nil
}

func diagnosticsProto(d agent.Diagnostics, now time.Time, version string) *localapiv1.Diagnostics {
	out := &localapiv1.Diagnostics{
		SchemaVersion:    SchemaVersion,
		TakenAt:          timestamppb.New(now),
		Os:               runtime.GOOS,
		AgentVersion:     version,
		Agent:            string(d.Agent),
		StatusUnreadable: d.StatusUnreadable,
		HostParts:        d.HostParts,
		Tun:              interfaceProto(d.TUN),
		LastApply:        applyProto(d.LastApply),
		Routes:           routesProto(d.Routes),
		PolicyRules:      rulesProto(d.Routes),
		Guard:            guardProto(d.Guard),
		KillSwitch:       killSwitchProto(d.KillSwitch),
		Dns:              dnsProto(d.DNS),
		ServiceDropIns:   &localapiv1.DiagDropIns{Unreadable: d.DropIns.Unreadable, Paths: d.DropIns.Paths},
		Service:          d.Service,
		LastRun:          &localapiv1.DiagLastRun{Unreadable: d.LastRun.Unreadable, Lines: traceLines(d.LastRun.Trace), Truncated: d.LastRun.Truncated},
	}
	if d.StatusUnreadable == "" {
		out.Status = statusProto(d.Status, version)
	}
	return out
}

func traceLines(trace string) []string {
	if trace == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(trace, "\n"), "\n")
}

func applyProto(a agent.ApplyReport) *localapiv1.DiagApply {
	if a.Unreadable != "" {
		return &localapiv1.DiagApply{Unreadable: a.Unreadable}
	}
	out := &localapiv1.DiagApply{Started: timestamp(a.Trace.Started), Took: durationpb.New(a.Trace.Took), Failed: string(a.Trace.Failed)}
	for _, s := range a.Trace.Steps {
		out.Steps = append(out.Steps, &localapiv1.DiagApplyStep{Step: string(s.Step), Took: durationpb.New(s.Took), Failed: s.Failed})
	}
	return out
}

func dnsProto(r dns.HostReport) *localapiv1.DiagDns {
	if r.Unreadable != "" {
		return &localapiv1.DiagDns{Unreadable: r.Unreadable}
	}
	out := &localapiv1.DiagDns{}
	for _, s := range r.Sources {
		src := &localapiv1.DiagDnsSource{Name: s.Name, Unreadable: s.Unreadable}
		if s.Unreadable == "" {
			src.Present = s.Present
			for _, res := range s.Resolvers {
				src.Resolvers = append(src.Resolvers, &localapiv1.DiagResolver{
					Interface: res.Interface, Scoped: res.Scoped, Servers: res.Servers, Domains: res.Domains, Search: res.Search,
					Order: uint32(max(res.Order, 0)), Flags: res.Flags, Reach: res.Reach, Options: res.Options, NodeWritten: res.NodeWritten,
				})
			}
		}
		out.Sources = append(out.Sources, src)
	}
	return out
}

func routesProto(in netcfg.Inspection) *localapiv1.DiagRoutes {
	if in.RoutesUnreadable != "" {
		return &localapiv1.DiagRoutes{Unreadable: in.RoutesUnreadable}
	}
	out := &localapiv1.DiagRoutes{}
	for _, r := range in.Routes {
		out.Routes = append(out.Routes, routeProto(r))
	}
	for _, r := range in.UnrecordedProto2 {
		out.UnrecordedProto2 = append(out.UnrecordedProto2, routeProto(r))
	}
	return out
}

func routeProto(r netcfg.HostRoute) *localapiv1.DiagRoute {
	owner := ""
	if r.Owner != 0 {
		owner = r.Owner.String()
	}
	return &localapiv1.DiagRoute{
		Owner: owner, Family: r.Family.String(), Destination: prefixString(r.Dst), Type: r.Type,
		Gateway: addrString(r.Gateway), Interface: r.Interface, Metric: uint32(max(r.Metric, 0)),
		Table: uint32(max(r.Table, 0)), Scope: r.Scope,
	}
}

func rulesProto(in netcfg.Inspection) *localapiv1.DiagRules {
	if in.RulesUnreadable != "" {
		return &localapiv1.DiagRules{Unreadable: in.RulesUnreadable}
	}
	out := &localapiv1.DiagRules{}
	for _, r := range in.Rules {
		out.Rules = append(out.Rules, &localapiv1.DiagRule{
			Owner: r.Owner.String(), Family: r.Family.String(), Priority: uint32(max(r.Priority, 0)),
			Table: uint32(max(r.Table, 0)), Destination: prefixString(r.Dst), Oif: r.Oif, Mark: r.Mark, Mask: r.Mask,
			Invert: r.Invert, SuppressPrefixlen: int32(max(min(r.SuppressPrefixlen, math.MaxInt32), -1)), Action: r.Action, Other: r.Other,
			Source: prefixString(r.Src), IpProtocol: uint32(r.Proto), SourcePort: uint32(r.SrcPort), DestinationPort: uint32(r.DstPort), Uid: r.UID,
		})
	}
	return out
}

// guardProto keeps each part of a guard read in part: present is unset (left out of
// the JSON) when it couldn't be told.
func guardProto(g routetable.GuardReport) *localapiv1.DiagGuard {
	if g.Unreadable != "" {
		return &localapiv1.DiagGuard{Unreadable: g.Unreadable, Where: g.Where}
	}
	out := &localapiv1.DiagGuard{
		Where:  g.Where,
		Rules:  guardRulesProto(g.Rules, g.RulesUnreadable),
		Exempt: &localapiv1.DiagPrefixes{Unreadable: g.ExemptUnreadable},
	}
	if !g.PresentUnknown {
		out.Present = &g.Present
	}
	if g.ExemptUnreadable == "" {
		for _, p := range g.Exempt {
			out.Exempt.Prefixes = append(out.Exempt.Prefixes, p.String())
		}
	}
	if nf := g.NFTables; nf != nil {
		out.Nftables = nftablesProto(nf)
	}
	if pf := g.PF; pf != nil {
		out.Pf = pfProto(pf)
	}
	return out
}

// killSwitchProto keeps a partial read's parts as guardProto does.
func killSwitchProto(k firewall.KillSwitchReport) *localapiv1.DiagKillSwitch {
	if k.Unreadable != "" {
		return &localapiv1.DiagKillSwitch{Unreadable: k.Unreadable, Where: k.Where}
	}
	out := &localapiv1.DiagKillSwitch{
		Where: k.Where,
		Rules: guardRulesProto(k.Rules, k.RulesUnreadable),
		Sets:  &localapiv1.DiagKillSwitchSets{Unreadable: k.SetsUnreadable},
	}
	if !k.PresentUnknown {
		out.Present = &k.Present
	}
	if k.SetsUnreadable == "" {
		for _, set := range k.Sets {
			ps := &localapiv1.DiagKillSwitchSet{Name: set.Name, Unreadable: set.Unreadable}
			if set.Unreadable == "" {
				ps.Entries = uint32(min(uint64(max(set.Entries, 0)), math.MaxUint32))
			}
			out.Sets.Sets = append(out.Sets.Sets, ps)
		}
	}
	if nf := k.NFTables; nf != nil {
		out.Nftables = nftablesProto(nf)
	}
	if pf := k.PF; pf != nil {
		out.Pf = &localapiv1.DiagKillSwitchPf{
			Enabled:   enabledProto(pf.Enabled, pf.EnabledUnreadable),
			Reference: referenceProto(pf.Reference, pf.ReferenceUnreadable),
		}
	}
	return out
}

func pfProto(pf *routetable.PFReport) *localapiv1.DiagPf {
	out := &localapiv1.DiagPf{
		Enabled:    enabledProto(pf.Enabled, pf.EnabledUnreadable),
		GuardCheck: &localapiv1.DiagPfGuardCheck{Unreadable: pf.GuardCheckUnreadable},
		Reference:  referenceProto(pf.Reference, pf.ReferenceUnreadable),
	}
	if pf.GuardCheckUnreadable == "" {
		c := out.GuardCheck
		c.State, c.MainRules, c.Skipped, c.AnchorsBefore = pf.GuardCheck, pf.MainRules, pf.Skipped, pf.AnchorsBefore
	}
	return out
}

func guardRulesProto(rules []routetable.GuardRuleReport, unreadable string) *localapiv1.DiagGuardRules {
	out := &localapiv1.DiagGuardRules{Unreadable: unreadable}
	if unreadable != "" {
		return out
	}
	for _, r := range rules {
		out.Rules = append(out.Rules, &localapiv1.DiagGuardRule{
			Chain: r.Chain, Text: r.Text, Counted: r.Counted, Packets: r.Packets, Bytes: r.Bytes,
			Evaluations: r.Evaluations, States: r.States,
		})
	}
	return out
}

func nftablesProto(nf *routetable.NFTablesReport) *localapiv1.DiagNftables {
	out := &localapiv1.DiagNftables{Dormant: nf.Dormant, ChainsUnreadable: nf.ChainsUnreadable}
	for _, c := range nf.Chains {
		out.Chains = append(out.Chains, &localapiv1.DiagNftChain{
			Name: c.Name, Hook: c.Hook, Priority: int32(max(min(c.Priority, math.MaxInt32), math.MinInt32)), Policy: c.Policy,
		})
	}
	return out
}

func enabledProto(on bool, unreadable string) *localapiv1.DiagPfEnabled {
	if unreadable != "" {
		return &localapiv1.DiagPfEnabled{Unreadable: unreadable}
	}
	return &localapiv1.DiagPfEnabled{Enabled: on}
}

func referenceProto(r *routetable.PFReferenceReport, unreadable string) *localapiv1.DiagPfReference {
	out := &localapiv1.DiagPfReference{Unreadable: unreadable}
	if unreadable != "" || r == nil {
		return out
	}
	out.Recorded, out.Stale, out.Pid, out.PidOnly = r.Recorded, r.Stale, uint32(max(r.Pid, 0)), r.PidOnly
	out.HeldUnreadable = r.HeldUnreadable
	if r.HeldUnreadable == "" {
		out.Held = r.Held
	}
	return out
}

func prefixString(p netip.Prefix) string {
	if !p.IsValid() {
		return ""
	}
	return p.String()
}

func addrString(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

func interfaceProto(r netcfg.InterfaceReport) *localapiv1.DiagInterface {
	if r.Unreadable != "" {
		return &localapiv1.DiagInterface{Unreadable: r.Unreadable}
	}
	out := &localapiv1.DiagInterface{
		Name: r.Name, Index: uint32(max(r.Index, 0)), Mtu: uint32(max(r.MTU, 0)), Up: r.Up, Running: r.Running,
	}
	for _, p := range r.Addrs {
		out.Addresses = append(out.Addresses, p.String())
	}
	return out
}

func (c *Client) Diagnose(ctx context.Context) (*localapiv1.Diagnostics, error) {
	resp, err := c.api.Diagnose(ctx, &localapiv1.DiagnoseRequest{})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetDiagnostics(), nil
}

// DiagnoseWait isn't sized to outlast the agent's own reads (a slow pf is up to 12
// pfctl calls at 15 s each): it is how long a person at the prompt waits on an
// agent that may be hung.
const DiagnoseWait = time.Minute

// HostReader takes the snapshot of the host without the agent, marked with
// presence.
type HostReader func(ctx context.Context, presence agent.AgentPresence) (agent.Diagnostics, error)

// DiagnoseOrReadHost is the agent's snapshot, or readHost's when no agent gives one:
// with no error if none runs, with an ErrServiceNotAnswering if one holds the socket
// but stays silent for wait.
// If an agent answers once the host has been read, it may have put the host back
// meanwhile, so the snapshot is no dead run's: it is marked, and comes with an
// ErrServiceRestarted. version is the reader's own.
func DiagnoseOrReadHost(ctx context.Context, socket string, wait time.Duration, readHost HostReader, version string, waiting io.Writer) (*localapiv1.Diagnostics, error) {
	presence := agent.AgentNotRunning
	var notAnswering error
	c, err := Dial(socket)
	switch {
	case err == nil:
		d, err := c.diagnoseWithin(ctx, wait, waiting)
		_ = c.Close()
		var silent silentAgent
		if err == nil || ctx.Err() != nil || !errors.As(err, &silent) {
			return d, err
		}
		presence = agent.AgentNotAnswering
		notAnswering = &clientError{fmt.Sprintf("%s (%s, within %s): the host was read without it", refusalMsg(ErrServiceNotAnswering, ""), silent.why(socket), wait), ErrServiceNotAnswering}
	case errors.Is(err, ErrServiceDown):
	case dialTimedOut(err):
		presence = agent.AgentNotAnswering
		notAnswering = &clientError{fmt.Sprintf("%s (%v): the host was read without it", refusalMsg(ErrServiceNotAnswering, ""), err), ErrServiceNotAnswering}
	default:
		return nil, err
	}
	hd, err := readHost(ctx, presence)
	if err != nil {
		return nil, errors.Join(notAnswering, err)
	}
	if answersNow(ctx, socket, min(wait, recheckWait)) {
		hd.Agent = agent.AgentRestartedDuringRead
		notAnswering = &clientError{fmt.Sprintf("%s (an agent answers at %s now, the host read as %s): the snapshot may hold what it put back", refusalMsg(ErrServiceRestarted, ""), socket, presence), ErrServiceRestarted}
	}
	return sanitized(diagnosticsProto(hd, time.Now(), version)), notAnswering
}

// recheckWait bounds a status call, which a started agent answers at once.
const recheckWait = 3 * time.Second

// waitingGrace passes before diag says it is waiting: an answering agent's snapshot
// usually comes first.
const waitingGrace = 2 * time.Second

// answersNow counts any refusal as an answer.
func answersNow(ctx context.Context, socket string, limit time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	c, err := Dial(socket)
	if err != nil {
		return false
	}
	defer func() { _ = c.Close() }()
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	_, err = c.api.GetStatus(ctx, &localapiv1.GetStatusRequest{})
	return !isSilent(err)
}

// isSilent reports a call that got no answer at all; a refusal is an answer.
func isSilent(err error) bool {
	var remote *grpckit.RemoteDomainError
	code := status.Code(err)
	return err != nil && !errors.As(err, &remote) && (code == codes.DeadlineExceeded || code == codes.Unavailable)
}

// diagnoseWithin is Diagnose bounded by wait, a call with no answer failing with a
// silentAgent. After a grace it says on waiting (nil: no one) how long it waits.
func (c *Client) diagnoseWithin(ctx context.Context, wait time.Duration, waiting io.Writer) (*localapiv1.Diagnostics, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if waiting != nil {
		said := make(chan struct{})
		say := time.AfterFunc(min(waitingGrace, wait/2), func() {
			defer close(said)
			_, _ = fmt.Fprintf(waiting, "the agent at %s holds the socket but hasn't answered: waiting up to %.0f s for it, then the host is read without it\n", c.path, wait.Seconds())
		})
		// The line is written before diag goes on to write to the same
		// stream.
		defer func() {
			if !say.Stop() {
				<-said
			}
		}()
	}
	resp, err := c.api.Diagnose(ctx, &localapiv1.DiagnoseRequest{})
	if isSilent(err) {
		return nil, silentAgent{status.Code(err)}
	}
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetDiagnostics(), nil
}

type silentAgent struct{ code codes.Code }

func (s silentAgent) Error() string { return s.code.String() }

func (s silentAgent) why(socket string) string {
	if s.code == codes.DeadlineExceeded {
		return "no snapshot from " + socket
	}
	return "the connection to " + socket + " failed with no answer"
}

// dialTimedOut: on Linux a full backlog is EAGAIN, which syscall.Errno counts as a
// timeout. macOS refuses it with ECONNREFUSED, which can't be told from a dead
// agent's socket: that is not running.
func dialTimedOut(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func WriteDiagnostics(w io.Writer, d *localapiv1.Diagnostics) error {
	return WriteJSON(w, d)
}

// ErrNotAFile: replacing a device, a directory or a symlink could change the host.
var ErrNotAFile = errors.New("not a regular file: refusing to replace it")

// WriteDiagnosticsFile refuses any symlink, whatever it points to: /dev/stdout is one
// to whatever stdout is, a file included.
func WriteDiagnosticsFile(path string, d *localapiv1.Diagnostics) (err error) {
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s: %w", path, ErrNotAFile)
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if err := WriteDiagnostics(f, d); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
