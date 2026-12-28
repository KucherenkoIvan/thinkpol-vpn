package supervisor

import (
	"encoding/json"
	"log/slog"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// GateOptions are a device's gate's, whose one space the process that runs it serves
// itself.
type GateOptions struct {
	Space            transport.SpaceID
	Transports       *transport.Registry
	TransportOptions map[string]json.RawMessage
	// Hold holds GateUID to r, by the physical network alone, or with nil takes that
	// away. It is called before a gate starts, every few seconds while one runs, and with
	// nil once none does.
	Hold func(r *firewall.Reach) error
	Log  *slog.Logger
}
