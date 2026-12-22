package agent

// EventKind is an edge, told once when it happens, never again while it holds.
type EventKind uint8

const (
	// A valid newer map has no section for the node (or the node started on
	// one).
	EventRemovedFromSpace EventKind = iota + 1
	EventBackInSpace
	// A device's data plane came up.
	EventTunnelRunning
	// The status of a running device says its OS may resolve names outside
	// the node's resolver (Status.DNSUnprotected). Told again once it said
	// otherwise or the data plane went down.
	EventDNSUnprotected
	// The status of a running data plane says the OS routing table doesn't
	// hold its rules: any DataPlane.RouteTable Error. Told again once it said
	// otherwise or the data plane went down.
	EventRouteTableNotEnforced
)

func (k EventKind) String() string {
	switch k {
	case EventRemovedFromSpace:
		return "removed_from_space"
	case EventBackInSpace:
		return "back_in_space"
	case EventTunnelRunning:
		return "tunnel_running"
	case EventDNSUnprotected:
		return "dns_not_protected"
	case EventRouteTableNotEnforced:
		return "route_table_not_enforced"
	}
	return "unknown"
}

// Event, like Status, holds nothing from the map but its version.
type Event struct {
	Kind       EventKind
	MapVersion uint64
}

// A nil emitter tells no one (a server's worker).
type emitter func(Event)

func (e emitter) emit(kind EventKind, version uint64) {
	if e != nil {
		e(Event{Kind: kind, MapVersion: version})
	}
}
