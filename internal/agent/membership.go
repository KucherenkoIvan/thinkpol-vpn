package agent

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/KucherenkoIvan/go-kernel/ddd"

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
	JoinRequest     = domain.JoinRequest
	JoinState       = domain.JoinState
	JoinProgress    = domain.JoinProgress
)

const (
	ConnectionStopped  = domain.ConnectionStopped
	ConnectionStarting = domain.ConnectionStarting
	ConnectionRunning  = domain.ConnectionRunning
	ConnectionRemoved  = domain.ConnectionRemoved
	ConnectionRetrying = domain.ConnectionRetrying
	ConnectionServing  = domain.ConnectionServing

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
)

const (
	needsIsolationMsg = `the map has this node relay, let traffic out or listen, which only a node that runs closed off does: ` +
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

// openMap's netmap.ErrNotRecipient, which comes with the map, means the node was removed
// from the space.
func openMap(envelope []byte, trust netmap.Trust, keys NodeKeys) (*netmap.Map, netmap.Section, error) {
	m, s, err := domain.OpenMap(envelope, trust, keys.Map, keys.ID)
	return m, s, withNodes(m, err)
}

// withNodes says which nodes a domain.OtherNodesSectionError is about.
func withNodes(m *netmap.Map, err error) error {
	if other := (*domain.OtherNodesSectionError)(nil); errors.As(err, &other) {
		return fmt.Errorf("map version %d: the section for this node's key is node %s's, the key file says %s: %w", m.Header().Version, other.Section, other.Node, err)
	}
	return err
}

// takeMap is whether m took the map; a refused one is counted, one merely not newer
// isn't.
func takeMap(m *domain.Membership, envelope []byte, log *slog.Logger, r *report) bool {
	err := m.TakeMap(envelope)
	switch version := m.Map().Header().Version; {
	case err == nil:
		return true
	case errors.Is(err, netmap.ErrNotNewer):
		log.Debug("map not newer, ignored", "version", version)
	default:
		log.Warn("map refused, keeping the current one", "version", version, "err", err, "details", ddd.DomainErrorDetails(err))
		r.set(func(p *report) { p.mapsRefused++ })
	}
	return false
}

func logRefused(log *slog.Logger, err error) {
	if err != nil {
		log.Error("connection", "err", err, "details", ddd.DomainErrorDetails(err))
	}
}

// tellRecorded logs what m and c recorded and tells it; call it once the report
// shows it.
func tellRecorded(m *domain.Membership, c *domain.Connection, log *slog.Logger, events emitter) {
	version := m.Map().Header().Version
	log = log.With("version", version)
	for _, ev := range append(m.PopEvents(), c.PopEvents()...) {
		switch ev {
		case domain.RemovedFromSpace:
			log.Warn("removed from space: the map has no section for this node; it carries nothing until a map includes it again")
			events.emit(EventRemovedFromSpace, version)
		case domain.BackInSpace:
			log.Info("back in space")
			events.emit(EventBackInSpace, version)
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
				log.Warn("rejected from the map: config.json doesn't allow it", "what", l.What, "problem", l.Why)
			}
		case domain.Connected:
			log.Info("tunnel running")
			events.emit(EventConnected, version)
		}
	}
}

// show runs under mu once p is shared.
func (p *report) show(m *domain.Membership, c *domain.Connection) {
	p.version, p.removed, p.mismatch, p.rejected, p.section = m.Map().Header().Version, m.Removed(), m.Mismatch(), m.Rejected(), m.Section()
	p.conn = c.State()
}
