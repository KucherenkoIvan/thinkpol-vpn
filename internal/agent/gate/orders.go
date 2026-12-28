package gate

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Start is the first order.
type Start struct {
	Version int
	// Transports are the transports' options (agent.TransportOptions).
	Transports map[string]json.RawMessage
}

// Listener is one of the node's public listeners.
type Listener struct {
	// ID is the supervisor's: a listener keeps it over the gate's restarts, and no
	// other gets it.
	ID uint32
	// Transport is the transport's name in the map; it must be a
	// transport.PacketRoutable or a transport.StreamRoutable.
	Transport string
	Settings  []byte
}

// SaysFD is the pipe that the gate writes to its supervisor on, a Said a line: unlike a
// socket it carries no descriptors.
const SaysFD = ipc.ControlFD + 1

// Said is how one listener does, or, without Heard, the answer to the supervisor's
// question for the counters.
type Said struct {
	Heard  *Heard
	Counts []Counts
}

// Heard is how a Listener does: it serves, or Err says why not, and the gate tries again.
type Heard struct {
	ID  uint32
	Err string
}

// SpaceLinks are what a space's own map says to accept, by transport.
type SpaceLinks struct {
	Space transport.SpaceID
	Links map[string][]transport.PeerLink
}

func StartMessage(options map[string]json.RawMessage) (ipc.Message, error) {
	return message(ipc.KindInit, Start{Version: ipc.Version, Transports: options})
}

// ListenMessage has the gate serve l on socket, bound and not listening yet.
func ListenMessage(l Listener, socket *os.File) (ipc.Message, error) {
	return message(ipc.KindListen, l, socket)
}

// WorkerMessage gives the gate its ends of the sockets to space's worker.
func WorkerMessage(space transport.SpaceID, ends [2]*os.File) ipc.Message {
	return ipc.Message{Kind: ipc.KindGate, Payload: space[:], Files: ends[:]}
}

func message(kind ipc.Kind, v any, files ...*os.File) (ipc.Message, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return ipc.Message{}, fmt.Errorf("gate: encode %v: %w", kind, err)
	}
	return ipc.Message{Kind: kind, Payload: b, Files: files}, nil
}
