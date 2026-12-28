package agent

import (
	"log/slog"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const (
	needsIsolationMsg = `the map has this node let traffic out, or listen or relay with LAN and tunnel off, which only a node that runs closed off does: ` +
		`it carries nothing; put "isolation" in place of "mode" in config.json and restart`
	needsModeMsg = `the map turns on LAN or tunnel for this node, which one that runs closed off doesn't do: ` +
		`it carries nothing; put "mode": "tunnel" or "lan" in place of "isolation" in config.json and restart`
)

func newMembership(m *netmap.Map, keys NodeKeys, closedOff bool, allowed domain.Allowed) (*domain.Membership, error) {
	return domain.NewMembership(m, keys.Map, keys.ID, closedOff, narrowTo(allowed, closedOff || gateRuns))
}

// narrowTo: listens is whether the node can open the ports of the build's transports. A
// plugin opens its own.
func narrowTo(a domain.Allowed, listens bool) domain.Narrow {
	built := buildTransports()
	return func(s netmap.Section) (netmap.Section, []domain.Rejected) {
		s, out := a.Narrow(s, func(name string) bool {
			t, _ := built.Get(name)
			_, alone := t.(transport.SelfListening)
			return alone
		})
		if listens {
			return s, out
		}
		s.Node.Listeners = slices.DeleteFunc(s.Node.Listeners, func(l netmap.Listener) bool { // Narrow's own
			_, ours := built.Get(l.Transport)
			if ours {
				out = append(out, domain.Rejected{What: l.Transport + " listener", Why: domain.ListenerLinuxOnly})
			}
			return ours
		})
		return s, out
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
				switch l.Why {
				case domain.DefaultNotUsable:
					why = "a default that this node can't use"
				case domain.ListenerLinuxOnly:
					why = "a member's machine lets others in by a public port on Linux only"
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
