package agent

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/crashtrace"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// Diagnostics is a snapshot of what the node changed on the host and what the
// host shows of it. A part the agent couldn't read says why in its Unreadable,
// so "nothing there" and "couldn't look" stay apart.
type Diagnostics struct {
	Agent            AgentPresence
	Status           Status
	StatusUnreadable string
	TUN              netcfg.InterfaceReport
	LastApply        ApplyReport
	// HostParts says Routes, Guard, KillSwitch and DNS were read. They name
	// public addresses, so they are taken only for root.
	HostParts bool
	// Routes, Guard and KillSwitch are read whatever the data plane's state, so
	// what a crashed or stopped run left shows too.
	Routes     netcfg.Inspection
	Guard      routetable.GuardReport
	KillSwitch firewall.KillSwitchReport
	DNS        dns.HostReport
	DropIns    DropInReport
	// Service is what Windows' service manager has of the service.
	Service []string
	// LastRun is taken only for root: a panic's message or the error a run
	// exited with may name a public address.
	LastRun domain.LastRun
}

// DropInReport lists drop-ins for the service's systemd unit
// (thinkpol.service.d/*.conf and service.d/*.conf). They are unsupported: one
// can change what the service runs behind config.json's back
// (docs/design/configuration.md "File formats").
type DropInReport struct {
	Unreadable string
	Paths      []string
}

const (
	UnreadableNoTUN     = "no TUN: the data plane is down"
	UnreadableNoApply   = "no Apply: the data plane is down or hasn't applied a map yet"
	UnreadableClosedOff = "the node runs closed off: its data planes run in its workers"
	UnreadableRootOnly  = "root only: it names public addresses"
)

// AgentPresence is whether an agent took a snapshot. Its values are JSON.
type AgentPresence string

const (
	AgentRunning AgentPresence = "running"
	// AgentNotRunning: nothing accepted the local API's connection, so root's
	// diag read the host itself.
	AgentNotRunning AgentPresence = "not_running"
	// AgentNotAnswering: something accepted the connection but no snapshot
	// came in time: root's diag read the host itself, beside an agent that
	// may still be changing it.
	AgentNotAnswering AgentPresence = "not_answering"
	// AgentRestartedDuringRead: root's diag read the host itself, and an
	// agent answered once it had: the host may hold what that agent put back
	// during the read.
	AgentRestartedDuringRead AgentPresence = "restarted_during_read"
)

const (
	UnreadableAgentNotRunning   = "the agent is not running: only it knows this; " + ConfigCheckHint
	UnreadableAgentNotAnswering = "the agent didn't answer: only it knows this"
)

// ConfigCheckHint: a start its settings stop says why nowhere else (no crash
// trace: KeepsCrashTrace).
const ConfigCheckHint = "`thinkpol config check`, run as root or an administrator, says whether its settings stop it"

var ErrDiagNeedsRoot = &NeedsRootError{Why: "no agent answered, and reading the host without it is root's: its parts name public addresses"}

// DiagnoseHost is the snapshot root's `thinkpol diag` takes itself when no
// agent answers. It only reads: no lock, no directory made, nothing written.
func DiagnoseHost(ctx context.Context, insp Inspector, presence AgentPresence, tracePath string) (Diagnostics, error) {
	if !IsRoot() {
		return Diagnostics{}, ErrDiagNeedsRoot
	}
	return diagnoseHost(ctx, insp, presence, tracePath), nil
}

func diagnoseHost(ctx context.Context, insp Inspector, presence AgentPresence, tracePath string) Diagnostics {
	why := UnreadableAgentNotRunning
	if presence == AgentNotAnswering {
		why = UnreadableAgentNotAnswering
	}
	return Diagnostics{
		Agent:            presence,
		StatusUnreadable: why,
		TUN:              netcfg.InterfaceReport{Unreadable: why},
		LastApply:        ApplyReport{Unreadable: why},
		HostParts:        true,
		Routes:           insp.Routes(),
		Guard:            insp.Guard(ctx),
		KillSwitch:       insp.KillSwitch(ctx),
		DNS:              insp.DNS(ctx),
		DropIns:          insp.DropIns(),
		Service:          insp.Service(),
		LastRun:          crashtrace.Read(tracePath),
	}
}

type ApplyReport struct {
	Unreadable string
	Trace      dataplane.ApplyTrace
}

// Inspector's readers only read; each says in its report why it couldn't. Every
// field must be set.
type Inspector struct {
	Interface  func(name string) netcfg.InterfaceReport
	Routes     func() netcfg.Inspection
	Guard      func(ctx context.Context) routetable.GuardReport
	KillSwitch func(ctx context.Context) firewall.KillSwitchReport
	DNS        func(ctx context.Context) dns.HostReport
	DropIns    func() DropInReport
	Service    func() []string
}

// Diagnose reads the status, the data plane's TUN name and its last Apply at
// once, and the TUN itself from the host after it: a data plane stopping in
// between shows as a TUN that can't be read.
func (n *common) Diagnose(ctx context.Context, withHostParts bool) Diagnostics {
	st, tun, last := n.report.forDiagnostics()
	d := Diagnostics{Status: st, TUN: netcfg.InterfaceReport{Unreadable: UnreadableNoTUN}, LastApply: ApplyReport{Unreadable: UnreadableNoApply},
		DropIns: n.plat.Inspect.DropIns(), Service: n.plat.Inspect.Service()}
	switch {
	case st.ClosedOff():
		d.TUN.Unreadable, d.LastApply.Unreadable = UnreadableClosedOff, UnreadableClosedOff
	case tun != "":
		d.TUN = n.plat.Inspect.Interface(tun)
	}
	if last != nil {
		d.LastApply = ApplyReport{Trace: *last}
	}
	if !withHostParts {
		d.Routes = netcfg.Inspection{RoutesUnreadable: UnreadableRootOnly, RulesUnreadable: UnreadableRootOnly}
		d.Guard = routetable.GuardReport{Unreadable: UnreadableRootOnly}
		d.KillSwitch = firewall.KillSwitchReport{Unreadable: UnreadableRootOnly}
		d.DNS = dns.HostReport{Unreadable: UnreadableRootOnly}
		if d.Status.LastRunCrashed || d.Status.LastRunUnreadable {
			d.LastRun = domain.LastRun{Unreadable: UnreadableRootOnly}
		}
		return d
	}
	d.LastRun = n.report.lastRunTrace()
	d.HostParts = true
	d.Routes = n.plat.Inspect.Routes()
	d.Guard = n.plat.Inspect.Guard(ctx)
	d.KillSwitch = n.plat.Inspect.KillSwitch(ctx)
	d.DNS = n.plat.Inspect.DNS(ctx)
	return d
}
