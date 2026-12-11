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

// Diagnose serves the snapshot: whole to root and the service's user, to
// the group without the parts that name public addresses.
func (s *server) Diagnose(ctx context.Context, _ *localapiv1.DiagnoseRequest) (*localapiv1.DiagnoseResponse, error) {
	c, ok := callerFrom(ctx)
	d := s.node.Diagnose(ctx, ok && s.policy.isAdmin(c))
	d.Agent = agent.AgentRunning
	return &localapiv1.DiagnoseResponse{Diagnostics: diagnosticsProto(d, time.Now(), s.version)}, nil
}

// diagnosticsProto is d on the wire, taken at now by an agent of version.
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
		LastRun:          &localapiv1.DiagLastRun{Unreadable: d.LastRun.Unreadable, Lines: traceLines(d.LastRun.Trace), Truncated: d.LastRun.Truncated},
	}
	if d.StatusUnreadable == "" {
		out.Status = statusProto(d.Status, version)
	}
	return out
}

// traceLines is a trace's lines, without the newline that ends the last.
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
		})
	}
	return out
}

// guardProto is g on the wire. A guard read in part has each part as it
// was read: rules and exempt are there (empty when there is no guard),
// present unset (left out of the JSON) when it couldn't be told.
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

// killSwitchProto is k on the wire, read in part as guardProto's guard
// is: rules and sets there (empty when there is no kill switch), present
// unset when it couldn't be told.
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

// guardRulesProto is the guard's or the kill switch's rules on the wire.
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

// prefixString and addrString are "" for the zero value.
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

// Diagnose is the node's diagnostics snapshot.
func (c *Client) Diagnose(ctx context.Context) (*localapiv1.Diagnostics, error) {
	resp, err := c.api.Diagnose(ctx, &localapiv1.DiagnoseRequest{})
	if err != nil {
		return nil, c.explain(err)
	}
	return sanitized(resp).GetDiagnostics(), nil
}

// DiagnoseWait bounds how long `thinkpol diag` waits for an agent that
// holds the socket before it reads the host itself (DiagnoseOrReadHost).
// It is not sized to outlast the agent's own reads (a slow pf is up to
// 12 pfctl calls at 15 s each): it is how long a person at the prompt
// waits on an agent that may be hung or stopped, after which the host's
// snapshot is the evidence kept.
const DiagnoseWait = time.Minute

// HostReader takes the snapshot of the host without the agent
// (agent.DiagnoseHost with the agent's readers), saying which it was of
// not running and not answering.
type HostReader func(ctx context.Context, presence agent.AgentPresence) (agent.Diagnostics, error)

// DiagnoseOrReadHost is `thinkpol diag`'s snapshot (TP-133): the
// agent's at socket; or, when nothing accepts the connection
// (ErrServiceDown: no socket, or a dead agent's), readHost's, read from
// the host itself, with no error; or, when something accepts it but no
// snapshot comes within wait (or the connection can't be made in time),
// readHost's too, returned with an ErrServiceNotAnswering: the evidence
// is kept, and the agent that didn't answer is still a failure. While it
// waits on an agent that holds the socket, it says so on waiting, once,
// after a short grace. When an agent answers at socket once the host has
// been read (launchd or systemd restarted it during the read, or the
// silent one came back), the snapshot says agent restarted_during_read
// and comes with an ErrServiceRestarted: the agent may have put the host
// back while it was read, so the snapshot is no dead run's. version is
// the reader's own, the snapshot's agent_version. readHost's error
// (root's alone: agent.ErrDiagNeedsRoot) comes with no snapshot. Any
// other failure, a refusal or the caller's ctx ending, is as Diagnose
// gives it.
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

// recheckWait bounds the call that asks, once the host is read, whether
// an agent answers now: a status, which a started agent gives at once.
const recheckWait = 3 * time.Second

// waitingGrace is how long diag waits on an agent that holds the socket
// before saying it is waiting: an answering agent's snapshot usually
// comes first, and then nothing is said.
const waitingGrace = 2 * time.Second

// answersNow reports whether an agent at socket answers a status call
// within limit: with the status, or with any refusal (a running
// service's not_running among them). A socket nothing accepts, or one
// that accepts and stays silent (a stopped agent's), does not answer.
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

// isSilent: a call that got no answer at all, no reply in time or the
// connection failing with nothing said; a refusal is an answer.
func isSilent(err error) bool {
	var remote *grpckit.RemoteDomainError
	code := status.Code(err)
	return err != nil && !errors.As(err, &remote) && (code == codes.DeadlineExceeded || code == codes.Unavailable)
}

// diagnoseWithin is Diagnose bounded by wait. A call that got no answer
// at all fails with a silentAgent: no snapshot in time, or the
// connection failing with nothing said (no gRPC handshake within its own
// connect timeout, or the agent dying mid-call). A refusal, the service's
// own not_running among them, is explained as Diagnose explains it. Past
// min(waitingGrace, wait/2) with no answer, it writes one line to waiting
// (nil: none) saying how long it waits.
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

// silentAgent is a Diagnose call that got no answer (diagnoseWithin).
type silentAgent struct{ code codes.Code }

func (s silentAgent) Error() string { return s.code.String() }

func (s silentAgent) why(socket string) string {
	if s.code == codes.DeadlineExceeded {
		return "no snapshot from " + socket
	}
	return "the connection to " + socket + " failed with no answer"
}

// dialTimedOut: Dial found a socket that something holds but couldn't
// connect in time, or (Linux) its backlog full, EAGAIN, which
// syscall.Errno counts as a timeout: a listener not accepting. macOS
// refuses a full backlog (ECONNREFUSED), which can't be told from a dead
// agent's socket: that is not running.
func dialTimedOut(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// WriteDiagnostics writes d as `thinkpol diag` prints it, the snapshot's
// v1 form: JSON with the schema's own field names (snake_case) and every
// field present, an unset one as its zero value or null.
func WriteDiagnostics(w io.Writer, d *localapiv1.Diagnostics) error {
	return WriteJSON(w, d)
}

// ErrNotAFile: -o names something there that isn't a regular file (a
// device, /dev/null, a directory, a symlink): replacing it could change
// the host.
var ErrNotAFile = errors.New("not a regular file: refusing to replace it")

// WriteDiagnosticsFile writes d as WriteDiagnostics does to a new file at
// path, mode 0600, synced, replacing what is there only if that is a
// regular file. Anything else there is refused (ErrNotAFile): a device
// (/dev/null), a directory, and any symlink, whatever it points to
// (/dev/stdout is a link through /proc/self/fd/1 to whatever stdout is,
// a file included); whoever means to replace a link removes it first. It
// is written beside path and renamed over it, so a reader never sees half
// of it.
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
