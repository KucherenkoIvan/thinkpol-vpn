package agent

import (
	"log/slog"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// The domain's, as the local API and the CLI see them.
type (
	ConnectionState = domain.ConnectionState
	Rejected        = domain.Rejected
	Allowed         = domain.Allowed
	TransportChoice = domain.TransportChoice

	KillSwitchStatus           = domain.KillSwitchStatus
	KillSwitchError            = domain.KillSwitchError
	KillSwitchNotEnforcedError = usecases.KillSwitchNotEnforcedError
	HostNotRestoredError       = ports.HostNotRestoredError

	JoinRequest  = domain.JoinRequest
	JoinState    = domain.JoinState
	JoinProgress = domain.JoinProgress
)

const (
	ConnectionStopped  = domain.ConnectionStopped
	ConnectionStarting = domain.ConnectionStarting
	ConnectionRunning  = domain.ConnectionRunning
	ConnectionRemoved  = domain.ConnectionRemoved
	ConnectionRetrying = domain.ConnectionRetrying
	ConnectionServing  = domain.ConnectionServing

	KillSwitchApplyFailed  = domain.KillSwitchApplyFailed
	KillSwitchRemoveFailed = domain.KillSwitchRemoveFailed
	KillSwitchUnsupported  = domain.KillSwitchUnsupported
	KillSwitchNotApplied   = domain.KillSwitchNotApplied

	JoinConnecting = domain.JoinConnecting
	JoinWaiting    = domain.JoinWaiting
	JoinApproved   = domain.JoinApproved
	JoinJoined     = domain.JoinJoined
	JoinUsed       = domain.JoinUsed
	JoinDeclined   = domain.JoinDeclined
	JoinEnded      = domain.JoinEnded
)

var (
	ErrNoExit           = domain.ErrNoExit
	ErrUnknownExit      = domain.ErrUnknownExit
	ErrUnknownNode      = domain.ErrUnknownNode
	ErrUnknownTransport = domain.ErrUnknownTransport
	ErrFallbackOnly     = domain.ErrFallbackOnly
	ErrAlreadyInSpace   = domain.ErrAlreadyInSpace
	ErrBadJoinName      = domain.ErrBadJoinName
	ErrConfigDiffers    = domain.ErrConfigDiffers

	ErrKillSwitchNotEnforced  = usecases.ErrKillSwitchNotEnforced
	ErrDNSUnprotected         = ports.ErrDNSUnprotected
	ErrSplitTunnelNotEnforced = ports.ErrSplitTunnelNotEnforced
	ErrSplitTunnelIncomplete  = ports.ErrSplitTunnelIncomplete
)

const (
	needsIsolationMsg = `the map has this node let traffic out, listen, or relay with LAN and tunnel off, which only a node that runs closed off does: ` +
		`it carries nothing; put "isolation" in place of "mode" in config.json and restart`
	needsModeMsg = `the map turns on LAN or tunnel for this node, which one that runs closed off doesn't do: ` +
		`it carries nothing; put "mode": "tunnel" or "lan" in place of "isolation" in config.json and restart`
)

func newMembership(m *netmap.Map, keys NodeKeys, closedOff bool, allowed Allowed) (*domain.Membership, error) {
	return domain.NewMembership(m, keys.Map, keys.ID, closedOff, narrowTo(allowed))
}

func narrowTo(a Allowed) domain.Narrow {
	built := buildTransports()
	return func(s netmap.Section) (netmap.Section, []Rejected) {
		return a.Narrow(s, func(name string) bool {
			t, _ := built.Get(name)
			_, alone := t.(transport.SelfListening)
			return alone
		})
	}
}

// logRecorded logs the events of m and c; call it once the report shows them.
func logRecorded(m *domain.Membership, c *domain.Connection, log *slog.Logger) {
	log = log.With("version", m.Map().Header().Version)
	for _, ev := range append(m.PopEvents(), c.PopEvents()...) {
		switch ev {
		case domain.RemovedFromSpace:
			log.Warn("removed from space: the map has no section for this node; it carries nothing until a map includes it again")
		case domain.BackInSpace:
			log.Info("back in space")
		case domain.MismatchBegan:
			msg := needsIsolationMsg
			if m.ClosedOff() {
				msg = needsModeMsg
			}
			log.Error(msg)
		case domain.MismatchEnded:
			log.Info("the map fits how this node runs again")
		case domain.PartsRejected:
			for _, l := range m.Rejected() {
				why := "config.json doesn't allow it"
				if l.Why == domain.DefaultNotUsable {
					why = "a default that this node can't use"
				}
				log.Warn("rejected from the map: "+why, "what", l.What, "problem", l.Why)
			}
		case domain.Connected:
			log.Info("tunnel running")
		}
	}
}

// show runs under mu once p is shared.
func (p *report) show(m *domain.Membership, c *domain.Connection) {
	p.version, p.removed, p.mismatch, p.rejected, p.section = m.Map().Header().Version, m.Removed(), m.Mismatch(), m.Rejected(), m.Section()
	p.conn = c.State()
}
