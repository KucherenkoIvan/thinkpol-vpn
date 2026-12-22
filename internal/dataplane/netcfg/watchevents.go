package netcfg

import "sync/atomic"

// WatchEvents counts, by kind, the events Watch signalled for, before Watch
// coalesces them, so a burst counts in full.
type WatchEvents struct {
	// Links: an interface came, went or changed flags; on macOS any interface
	// message.
	Links uint64
	// Addresses is macOS only: Linux watches the on-link routes that come with
	// an address, as Routes.
	Addresses uint64
	// Routes are other software's or the kernel's.
	Routes uint64
	// OwnRoutes: a route of thinkpol's (Linux: this owner's) went, or on macOS
	// changed in place, whoever did it: the event doesn't say.
	OwnRoutes uint64
	// Rules: a rule of this owner came or went, or one that couldn't be read
	// (Linux).
	Rules uint64
	// Lost: events assumed to matter though unseen: the kernel dropped them,
	// or on macOS a read couldn't be parsed.
	Lost uint64
}

type EventCounter interface {
	WatchEvents() WatchEvents
}

type watchEvent int

const (
	eventNone watchEvent = iota
	eventLink
	eventAddress
	eventRoute
	eventOwnRoute
	eventRule
	eventLost
)

type watchTally struct {
	links, addresses, routes, ownRoutes, rules, lost atomic.Uint64
}

func (t *watchTally) add(e watchEvent) {
	switch e {
	case eventLink:
		t.links.Add(1)
	case eventAddress:
		t.addresses.Add(1)
	case eventRoute:
		t.routes.Add(1)
	case eventOwnRoute:
		t.ownRoutes.Add(1)
	case eventRule:
		t.rules.Add(1)
	case eventLost:
		t.lost.Add(1)
	}
}

func (t *watchTally) events() WatchEvents {
	return WatchEvents{
		Links: t.links.Load(), Addresses: t.addresses.Load(), Routes: t.routes.Load(),
		OwnRoutes: t.ownRoutes.Load(), Rules: t.rules.Load(), Lost: t.lost.Load(),
	}
}
