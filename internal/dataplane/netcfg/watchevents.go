package netcfg

import "sync/atomic"

// WatchEvents counts, by kind, the events a configurator's Watch
// signalled for since it opened: each event, before Watch coalesces them,
// so a burst counts in full. What drives an owner's re-applies, without
// root (the agent's status shows them).
type WatchEvents struct {
	// Links: an interface came, went or changed flags; on macOS any
	// interface message.
	Links uint64
	// Addresses: an interface's address came or went (macOS; Linux
	// watches the on-link routes that come with one, as Routes).
	Addresses uint64
	// Routes: a route Watch watches came, went or changed.
	Routes uint64
	// Rules: a rule of this owner came or went, or one that couldn't be
	// read (Linux).
	Rules uint64
	// Lost: the kernel dropped events (the socket overflowed) or a message
	// couldn't be parsed: assumed to matter.
	Lost uint64
}

// EventCounter is a Configurator whose Watch counts its events.
type EventCounter interface {
	WatchEvents() WatchEvents
}

// watchEvent is the kind of an event Watch signals for; eventNone is one
// that doesn't call for an Apply.
type watchEvent int

const (
	eventNone watchEvent = iota
	eventLink
	eventAddress
	eventRoute
	eventRule
	eventLost
)

// watchTally is a configurator's WatchEvents, counted by its watchers'
// goroutines.
type watchTally struct {
	links, addresses, routes, rules, lost atomic.Uint64
}

func (t *watchTally) add(e watchEvent) {
	switch e {
	case eventLink:
		t.links.Add(1)
	case eventAddress:
		t.addresses.Add(1)
	case eventRoute:
		t.routes.Add(1)
	case eventRule:
		t.rules.Add(1)
	case eventLost:
		t.lost.Add(1)
	}
}

func (t *watchTally) events() WatchEvents {
	return WatchEvents{
		Links: t.links.Load(), Addresses: t.addresses.Load(), Routes: t.routes.Load(),
		Rules: t.rules.Load(), Lost: t.lost.Load(),
	}
}
